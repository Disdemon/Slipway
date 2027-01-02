package build

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Defaults for the BuildKit daemon on a builder.
const (
	DefaultImage  = "moby/buildkit:v0.35.2"
	DefaultName   = "dokforge-buildkit"
	DefaultVolume = "dokforge-buildkit"
)

// Container labels. LabelManaged matches the reconciler's; the daemon has no
// workload label, so the workload reconciler never touches it.
const (
	labelManaged  = "dokforge.managed"
	labelSpecHash = "dokforge.spec-hash"
	// LabelBuildKit marks the BuildKit container with its node ID.
	LabelBuildKit = "dokforge.buildkit"
)

// CacheShare is the most of the disk BuildKit's build cache may hold; past
// it, BuildKit drops the least recently used cache first. See
// docs/adr/0025-image-cleanup.md.
const CacheShare = "20%"

// daemonTOML is BuildKit's configuration.
const daemonTOML = `# Written by dok-agent: changes are overwritten. See docs/adr/0025-image-cleanup.md.
[worker.oci]
  gc = true
  maxUsedSpace = "` + CacheShare + `"
`

// configMount is where buildkitd reads its configuration.
const configMount = "/etc/buildkit"

// MaxLogTail is how much of the end of a build log is reported.
const MaxLogTail = 64 << 10

// DefaultTimeout is how long a build may take when dokd does not say. See
// docs/adr/0128-ending-builds.md.
const DefaultTimeout = time.Hour

// tokenEnv carries a git token to buildctl, which passes it to BuildKit as a
// build secret.
const tokenEnv = "DOKFORGE_GIT_TOKEN"

// Docker is what the runner needs from the Docker daemon. *docker.Client
// implements it.
type Docker interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	RemoveContainer(ctx context.Context, id string) error
	Info(ctx context.Context) (docker.Info, error)
	Exec(ctx context.Context, containerID string, cmd, env []string, stdout, stderr io.Writer) (int, error)
	LoadImage(ctx context.Context, tarball io.Reader) error
	TagImage(ctx context.Context, source, target string) error
	PushImage(ctx context.Context, ref string) error
	RemoveImage(ctx context.Context, ref string) error
}

// Runner runs the builds in a builder node's desired state, one at a time.
// See docs/adr/0007-builds-from-git.md.
type Runner struct {
	Docker Docker
	NodeID string
	// Current returns the newest desired state, or nil before one arrives.
	Current func() *agentv1.DesiredState
	// Changed returns a channel that is closed when the desired state changes.
	Changed func() <-chan struct{}
	// Connected reports whether dokd answers. No build starts while it does
	// not: most need something of it. Nil means yes.
	Connected func() bool
	// Secrets returns a build's repository token and variables.
	Secrets func(ctx context.Context, workload string, number uint64) (*agentv1.GetBuildSecretsResponse, error)
	// Source writes the source uploaded for a build, a gzipped tar
	// archive, to w. It is unpacked into SourceDir, a directory on this
	// server that the BuildKit container sees. See
	// docs/adr/0020-dokforge-toml.md.
	Source    func(ctx context.Context, workload string, number uint64, w io.Writer) error
	SourceDir string
	// ConfigDir is where the runner writes BuildKit's buildkitd.toml, which
	// caps its build cache (CacheShare). Empty leaves BuildKit's defaults.
	ConfigDir string
	// hubMirror is asked for Docker Hub's images first. Only the tests set it:
	// CI runners share addresses, and Docker Hub limits each. Needs ConfigDir.
	hubMirror string
	// Registry returns the host:port of the node's registry while it
	// serves, or "". Each image built is pushed there, for other nodes to
	// pull. See docs/adr/0017-registry.md.
	Registry func() string
	// Pushing, if set, is called before an image is pushed there, and what
	// it returns once it is.
	Pushing func(ctx context.Context, waiting func()) (done func(), err error)
	// Arch picks the Railpack CLI to download; empty means this machine's.
	Arch string
	// OnStatus receives the status of every build in the desired state
	// whenever one changes.
	OnStatus func([]*agentv1.BuildStatus)
	Log      *slog.Logger

	// Image, Name and Volume default to the Default* constants.
	Image  string
	Name   string
	Volume string
	// Interval is how often the runner looks again without a change; 10s
	// by default. ReportInterval is how often a running build's log is
	// reported; 2s by default.
	Interval       time.Duration
	ReportInterval time.Duration
	// ReadyTimeout bounds waiting for a new BuildKit daemon; 60s by default.
	ReadyTimeout time.Duration
	PullTimeout  time.Duration
	// RetryWait is how long the first wait before another try lasts; 5s by
	// default. Patience is how long a build waits for a Docker or a dokd that
	// does not answer; 10 minutes by default.
	RetryWait time.Duration
	Patience  time.Duration

	mu       sync.Mutex
	statuses map[key]*agentv1.BuildStatus
	order    []key
	ready    string // the daemon container known to answer
	info     *docker.Info
	stopped  bool // no daemon runs, as the node is not a builder
}

type key struct {
	workload string
	number   uint64
}

func (r *Runner) defaults() {
	if r.Image == "" {
		r.Image = DefaultImage
	}
	if r.Name == "" {
		r.Name = DefaultName
	}
	if r.Volume == "" {
		r.Volume = DefaultVolume
	}
	if r.Interval == 0 {
		r.Interval = 10 * time.Second
	}
	if r.ReportInterval == 0 {
		r.ReportInterval = 2 * time.Second
	}
	if r.ReadyTimeout == 0 {
		r.ReadyTimeout = time.Minute
	}
	if r.RetryWait == 0 {
		r.RetryWait = 5 * time.Second
	}
	if r.Patience == 0 {
		r.Patience = 10 * time.Minute
	}
	if r.Log == nil {
		r.Log = slog.Default()
	}
	if r.statuses == nil {
		r.statuses = map[key]*agentv1.BuildStatus{}
	}
}

// Run runs builds until ctx is done.
func (r *Runner) Run(ctx context.Context) {
	r.defaults()
	for {
		changed := r.Changed()
		ran := r.Pass(ctx)
		if ctx.Err() != nil {
			return
		}
		if ran {
			continue // look for the next build straight away
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(r.Interval):
		}
	}
}

// Pass brings the statuses in step with the desired state and runs the
// oldest queued build, if there is one. It reports whether it ran one.
func (r *Runner) Pass(ctx context.Context) bool {
	r.defaults()
	ds := r.Current()
	if ds == nil {
		return false
	}
	settings := ds.GetBuilder()
	if settings == nil {
		r.stopDaemon(ctx)
	}
	job := r.track(ds.GetBuilds())
	if job == nil || settings == nil || r.away() {
		return false
	}
	r.run(ctx, settings, job)
	return true
}

// away reports whether dokd does not answer.
func (r *Runner) away() bool { return r.Connected != nil && !r.Connected() }

// dockerTries is how often something is tried that Docker answers with an
// error, and buildTries how often a build is that Docker ended.
const (
	dockerTries = 3
	buildTries  = 2
)

// patiently does what a build needs before its first step, and tries again
// while whoever it asks is away: dokd or Docker may only be restarting, and
// every build that waits would fail for it, one after the other.
func (r *Runner) patiently(ctx context.Context, log io.Writer, who string, tries int, away func(error) bool, do func() error) error {
	until := time.Now().Add(r.Patience)
	said := false
	for try := 1; ; try++ {
		err := do()
		if err == nil || ctx.Err() != nil {
			return err
		}
		gone := away(err)
		if gone && time.Now().After(until) || !gone && try >= tries {
			return err
		}
		if gone && !said {
			said = true
			fmt.Fprintf(log, "%s does not answer. Waiting for it.\n", who)
		}
		r.Log.Warn("build: trying again", "who", who, "err", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(min(time.Duration(try)*r.RetryWait, 30*time.Second)):
		}
	}
}

// dokdAway reports whether an error is of a dokd that does not answer,
// rather than what it answered.
func (r *Runner) dokdAway(err error) bool {
	code := status.Code(err)
	return r.away() || code == codes.Unavailable || code == codes.DeadlineExceeded || code == codes.Canceled
}

// dockerAway reports whether Docker does not answer.
func (r *Runner) dockerAway(ctx context.Context) bool {
	_, err := r.Docker.Info(ctx)
	return err != nil && ctx.Err() == nil
}

// cutOffError is how a build ended whose command did not end by itself, as when
// Docker restarts and ends BuildKit with everything in it. It says nothing
// about the build.
type cutOffError struct{ error }

func (e cutOffError) Unwrap() error { return e.error }

// cutOff reports whether that is how a build ended.
func (r *Runner) cutOff(ctx context.Context, err error) bool {
	var cut cutOffError
	return errors.As(err, &cut) || r.dockerAway(ctx)
}

// track forgets builds no longer in the desired state, queues new ones, and
// returns the first that is still queued.
func (r *Runner) track(jobs []*agentv1.Build) *agentv1.Build {
	r.mu.Lock()
	defer r.mu.Unlock()
	listed := map[key]bool{}
	r.order = r.order[:0]
	var next *agentv1.Build
	for _, j := range jobs {
		k := key{j.GetWorkload(), j.GetNumber()}
		if listed[k] {
			continue
		}
		listed[k] = true
		r.order = append(r.order, k)
		st, ok := r.statuses[k]
		if !ok {
			st = &agentv1.BuildStatus{Workload: k.workload, Number: k.number, State: agentv1.BuildState_BUILD_STATE_QUEUED}
			r.statuses[k] = st
		}
		if next == nil && st.GetState() == agentv1.BuildState_BUILD_STATE_QUEUED {
			next = j
		}
	}
	for k := range r.statuses {
		if !listed[k] {
			delete(r.statuses, k)
		}
	}
	r.publishLocked()
	return next
}

func (r *Runner) listed(k key) bool {
	ds := r.Current()
	for _, j := range ds.GetBuilds() {
		if j.GetWorkload() == k.workload && j.GetNumber() == k.number {
			return ds.GetBuilder() != nil
		}
	}
	return false
}

func (r *Runner) setStatus(k key, state agentv1.BuildState, message string, log *logTail, variables bool, site *agentv1.FoundSite) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.statuses[k]; !ok {
		return // no longer wanted
	}
	st := &agentv1.BuildStatus{Workload: k.workload, Number: k.number, State: state, Message: message, Variables: variables, Site: site}
	if log != nil {
		st.LogTail, st.LogSize = log.snapshot()
	}
	r.statuses[k] = st
	r.publishLocked()
}

func (r *Runner) publishLocked() {
	if r.OnStatus == nil {
		return
	}
	out := make([]*agentv1.BuildStatus, 0, len(r.order))
	for _, k := range r.order {
		if st, ok := r.statuses[k]; ok {
			out = append(out, st)
		}
	}
	r.OnStatus(out)
}

// Statuses returns the current build statuses, in desired-state order.
func (r *Runner) Statuses() []*agentv1.BuildStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*agentv1.BuildStatus, 0, len(r.order))
	for _, k := range r.order {
		if st, ok := r.statuses[k]; ok {
			out = append(out, st)
		}
	}
	return out
}

// run builds one job and records the outcome. A build that leaves the
// desired state while it runs is stopped, and so is one that takes too long:
// the builds behind it wait for it.
func (r *Runner) run(ctx context.Context, settings *agentv1.BuilderSettings, job *agentv1.Build) {
	k := key{job.GetWorkload(), job.GetNumber()}
	limit := time.Duration(job.GetTimeoutSeconds()) * time.Second
	if limit == 0 {
		limit = DefaultTimeout
	}
	buildCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	go func() {
		for {
			changed := r.Changed()
			if !r.listed(k) {
				cancel()
				return
			}
			select {
			case <-buildCtx.Done():
				return
			case <-changed:
			}
		}
	}()

	log := newLogTail(MaxLogTail)
	r.setStatus(k, agentv1.BuildState_BUILD_STATE_RUNNING, "", log, false, nil)
	r.Log.Info("build started", "workload", k.workload, "build", k.number, "commit", job.GetCommit())
	start := time.Now()

	reportDone := make(chan struct{})
	var reporting sync.WaitGroup
	reporting.Add(1)
	go func() {
		defer reporting.Done()
		t := time.NewTicker(r.ReportInterval)
		defer t.Stop()
		for {
			select {
			case <-reportDone:
				return
			case <-t.C:
				r.setStatus(k, agentv1.BuildState_BUILD_STATE_RUNNING, "", log, false, nil)
			}
		}
	}()
	var site *agentv1.FoundSite
	var err error
	for try := 1; ; try++ {
		if site, err = r.build(buildCtx, settings, job, log); err == nil || buildCtx.Err() != nil || try == buildTries || !r.cutOff(buildCtx, err) {
			break
		}
		r.Log.Warn("build cut off, starting again", "workload", k.workload, "build", k.number, "err", err)
		log.flush()
		fmt.Fprintf(log, "\nDocker ended this build, as when it restarts. Starting again.\n\n")
	}
	close(reportDone)
	reporting.Wait()

	switch {
	case ctx.Err() != nil:
		// The agent is stopping. The build stays in the desired state and
		// runs again when the agent is back.
		return
	case err != nil && errors.Is(buildCtx.Err(), context.DeadlineExceeded) && r.listed(k):
		message := fmt.Sprintf("stopped after %s, the longest this build may take. If it needs longer, raise the limit in the service's settings; if not, a step of it is stuck", workload.ShortDuration(limit))
		log.flush()
		fmt.Fprintf(log, "\nBuild failed: %s\n", message)
		log.flush()
		r.setStatus(k, agentv1.BuildState_BUILD_STATE_FAILED, message, log, false, nil)
		r.Log.Warn("build took too long", "workload", k.workload, "build", k.number, "limit", limit)
	case errors.Is(buildCtx.Err(), context.Canceled) || !r.listed(k):
		// Also when it ended just as it left the desired state, before the
		// watcher stopped it.
		r.Log.Info("build canceled", "workload", k.workload, "build", k.number)
		return
	case err != nil:
		message := log.redact(err.Error())
		fmt.Fprintf(log, "\nBuild failed: %s\n", message)
		log.flush()
		r.setStatus(k, agentv1.BuildState_BUILD_STATE_FAILED, message, log, false, nil)
		r.Log.Warn("build failed", "workload", k.workload, "build", k.number, "err", message)
	default:
		fmt.Fprintf(log, "\nBuilt %s in %s.\n", job.GetImage(), time.Since(start).Round(time.Second))
		log.flush()
		// A build with variables that succeeded was given them: without
		// this, dokd would not deploy it.
		r.setStatus(k, agentv1.BuildState_BUILD_STATE_SUCCEEDED, "", log, job.GetVariables(), site)
		r.Log.Info("build succeeded", "workload", k.workload, "build", k.number, "image", job.GetImage(),
			"took", time.Since(start).Round(time.Second))
	}
}

func (r *Runner) build(ctx context.Context, settings *agentv1.BuilderSettings, job *agentv1.Build, log *logTail) (*agentv1.FoundSite, error) {
	if isUpload(job) {
		fmt.Fprintf(log, "Building uploaded source %s\n", job.GetCommit())
	} else {
		fmt.Fprintf(log, "Building %s at %s\n", job.GetRepository(), job.GetCommit())
	}
	var daemon string
	if err := r.patiently(ctx, log, "Docker", dockerTries, func(error) bool { return r.dockerAway(ctx) }, func() (err error) {
		daemon, err = r.ensureDaemon(ctx, settings, log)
		return err
	}); err != nil {
		return nil, fmt.Errorf("start BuildKit: %w", err)
	}
	var secrets *agentv1.GetBuildSecretsResponse
	if job.GetPrivate() || job.GetVariables() || job.GetRegistryLogins() {
		if r.Secrets == nil {
			return nil, errors.New("this agent cannot fetch repository tokens or build variables")
		}
		if err := r.patiently(ctx, log, "dokd", 1, r.dokdAway, func() (err error) {
			secrets, err = r.Secrets(ctx, job.GetWorkload(), job.GetNumber())
			return err
		}); err != nil {
			return nil, fmt.Errorf("get the build's secrets: %w", err)
		}
	}
	vars, err := varsOf(secrets)
	if err != nil {
		return nil, err
	}
	logins := imageauth.FromProto(secrets.GetRegistryLogins())
	for _, l := range logins {
		vars.mask = append(vars.mask, l.Password)
	}
	log.hide(vars.masked())
	vars.describe(log)
	if len(logins) > 0 {
		vars.auth = authDir(job)
		defer r.signOut(ctx, daemon, vars.auth)
		if err := r.signIn(ctx, daemon, vars.auth, logins, log); err != nil {
			return nil, fmt.Errorf("sign in to registries: %w", err)
		}
	}
	if isUpload(job) {
		return r.buildUpload(ctx, daemon, job, vars, log)
	}
	var token string
	if job.GetPrivate() {
		token = secrets.GetGitToken()
	}
	cmd, err := buildctlCommand(job, token != "")
	if err != nil {
		return nil, err
	}
	cmd = append(cmd, vars.dockerfileFlags()...)
	env := vars.env()
	var site *agentv1.FoundSite
	if token != "" {
		env = append(env, tokenEnv+"="+tokenSecret(job, token))
	}
	if builderFor(job) != BuilderDockerfile {
		work := workDir(job)
		defer r.cleanWork(ctx, daemon, work)
		method, found, err := r.prepare(ctx, daemon, job, work, vars, env, token != "", log)
		if err != nil {
			return nil, err
		}
		if method == BuilderRailpack {
			site = found
			// The source is already here: no token needed.
			cmd, env = railpackCommand(job, work, vars), vars.env()
		}
	}

	return site, r.buildImage(ctx, daemon, job, cmd, env, log)
}

// buildUpload builds uploaded source: unpacked here, then built as a local
// directory, with its Dockerfile or with Railpack.
func (r *Runner) buildUpload(ctx context.Context, daemon string, job *agentv1.Build, vars buildVars, log *logTail) (*agentv1.FoundSite, error) {
	fmt.Fprintf(log, "Fetching the uploaded source\n")
	var dir string
	var cleanup func()
	err := r.patiently(ctx, log, "dokd", 1, r.dokdAway, func() (err error) {
		dir, cleanup, err = r.fetchSource(ctx, job)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("fetch the uploaded source: %w", err)
	}
	defer cleanup()
	var site *agentv1.FoundSite
	cmd := append(localCommand(job, dir), vars.dockerfileFlags()...)
	if builderFor(job) != BuilderDockerfile {
		work := workDir(job)
		defer r.cleanWork(ctx, daemon, work)
		method, found, err := r.prepareLocal(ctx, daemon, job, work, dir, vars, log)
		if err != nil {
			return nil, err
		}
		if method == BuilderRailpack {
			site = found
			cmd = railpackCommand(job, work, vars)
		}
	}
	return site, r.buildImage(ctx, daemon, job, cmd, vars.env(), log)
}

// buildImage runs a buildctl command that writes an image, loads it into
// Docker and pushes it to the node's registry.
func (r *Runner) buildImage(ctx context.Context, daemon string, job *agentv1.Build, cmd, env []string, log *logTail) error {
	// buildctl writes the image tarball to stdout, which goes straight into
	// docker load; its progress goes to stderr, which is the build log.
	pr, pw := io.Pipe()
	loaded := make(chan error, 1)
	go func() {
		err := r.Docker.LoadImage(ctx, pr)
		if err != nil {
			pr.CloseWithError(err)
		} else {
			_, _ = io.Copy(io.Discard, pr)
		}
		loaded <- err
	}()
	code, execErr := r.buildctl(ctx, daemon, cmd, env, pw, log)
	log.flush()
	pw.CloseWithError(execErr)
	loadErr := <-loaded

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case execErr != nil && loadErr != nil:
		return fmt.Errorf("load the image into Docker: %w", loadErr)
	case execErr != nil:
		return cutOffError{fmt.Errorf("run buildctl: %w", execErr)}
	case code > 128: // ended by a signal
		return cutOffError{failure(log, code)}
	case code != 0:
		return failure(log, code)
	case loadErr != nil:
		return fmt.Errorf("load the image into Docker: %w", loadErr)
	}
	ok, err := r.Docker.ImageExists(ctx, job.GetImage())
	if err != nil {
		return fmt.Errorf("check the image: %w", err)
	}
	if !ok {
		return fmt.Errorf("the build finished but %s is not in Docker", job.GetImage())
	}
	return r.push(ctx, job.GetImage(), log)
}

// buildctl runs a buildctl command of a build. Docker leaves a command running
// when whoever started it goes away, and buildctl keeps the build going: one
// that is given up is ended, which has BuildKit stop its steps.
func (r *Runner) buildctl(ctx context.Context, daemon string, cmd, env []string, stdout, stderr io.Writer) (int, error) {
	code, err := r.Docker.Exec(ctx, daemon, cmd, env, stdout, stderr)
	if ctx.Err() != nil {
		killCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		// What a build writes is its own, so it tells its command apart.
		if err := r.shell(killCtx, daemon, killScript, "OUTPUT="+cmd[slices.Index(cmd, "--output")+1]); err != nil {
			r.Log.Warn("end a build's command", "err", err)
		}
	}
	return code, err
}

// killScript ends the processes that have $OUTPUT as an argument.
const killScript = `for p in /proc/[0-9]*; do
  if tr '\0' '\n' < "$p/cmdline" 2>/dev/null | grep -qxF "$OUTPUT"; then kill "${p#/proc/}" 2>/dev/null; fi
done
true`

// push copies a built image to the node's registry, if it runs. Without one
// the image stays only on this node, as before the mesh.
func (r *Runner) push(ctx context.Context, image string, log io.Writer) error {
	if r.Registry == nil {
		return nil
	}
	addr := r.Registry()
	if addr == "" {
		fmt.Fprintf(log, "\nNo registry on this server: the image stays here.\n")
		return nil
	}
	remote := addr + "/" + strings.TrimPrefix(image, workload.BuiltImageRegistry+"/")
	fmt.Fprintf(log, "\nPushing %s\n", remote)
	if err := r.Docker.TagImage(ctx, image, remote); err != nil {
		return fmt.Errorf("tag the image for the registry: %w", err)
	}
	// The registry's name for it is not needed once pushed.
	defer func() {
		if err := r.Docker.RemoveImage(context.WithoutCancel(ctx), remote); err != nil {
			r.Log.Warn("remove the registry tag", "image", remote, "err", err)
		}
	}()
	if r.Pushing != nil {
		done, err := r.Pushing(ctx, func() { fmt.Fprintf(log, "Waiting for the registry to be done deleting old images\n") })
		if err != nil {
			return err
		}
		defer done()
	}
	if err := r.Docker.PushImage(ctx, remote); err != nil {
		return fmt.Errorf("push the image to the registry: %w", err)
	}
	return nil
}

// authDir is where a build's registry sign-ins are while it runs: in memory,
// as a file there does not outlive the container.
func authDir(job *agentv1.Build) string {
	return fmt.Sprintf("/dev/shm/dokforge-auth/%s-%d", job.GetWorkload(), job.GetNumber())
}

// signIn writes the Docker config buildctl signs in to registries with, for
// the images a build starts from. Only buildctl reads it: the build's own
// commands run in containers that do not see it.
func (r *Runner) signIn(ctx context.Context, daemon, dir string, logins []imageauth.Login, log io.Writer) error {
	names := make([]string, 0, len(logins))
	for _, l := range logins {
		names = append(names, l.Address)
	}
	fmt.Fprintf(log, "Signing in for %s\n", strings.Join(names, ", "))
	return r.shell(ctx, daemon, `umask 077 && mkdir -p "$D" && printf %s "$C" > "$D/config.json"`,
		"D="+dir, "C="+string(imageauth.DockerConfig(logins)))
}

func (r *Runner) signOut(ctx context.Context, daemon, dir string) {
	if err := r.shell(context.WithoutCancel(ctx), daemon, `rm -rf "$D"`, "D="+dir); err != nil {
		r.Log.Warn("remove the build's registry sign-ins", "dir", dir, "err", err)
	}
}

// refusedPull adds what to do to the error of a build a registry gave no
// image.
func refusedPull(msg string) error {
	err := errors.New(msg)
	if !strings.Contains(msg, "failed to resolve source metadata") && !strings.Contains(msg, "failed to authorize") || !imageauth.Denied(err) {
		return err
	}
	return fmt.Errorf("%w. An image this build starts from does not exist, or is private: check its name, and the sign-in for its registry in Settings → Registries", err)
}

// failure explains a build that buildctl reported as failed, using the last
// error line BuildKit printed.
func failure(log *logTail, code int) error {
	text, _ := log.snapshot()
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if msg, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "error: "); ok {
			return refusedPull(msg)
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" && !strings.HasPrefix(l, "Building ") {
			return fmt.Errorf("buildctl exited with code %d: %s", code, l)
		}
	}
	return fmt.Errorf("buildctl exited with code %d", code)
}

// buildctlCommand is the buildctl invocation for a job. BuildKit fetches the
// repository at the commit itself and reads the Dockerfile from it.
func buildctlCommand(job *agentv1.Build, withToken bool) ([]string, error) {
	u, err := url.Parse(job.GetRepository())
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("repository %q is not an https URL", job.GetRepository())
	}
	cmd := []string{
		"buildctl", "build",
		"--progress=plain",
		"--frontend=dockerfile.v0",
		"--opt", "context=" + gitSource(job),
		"--opt", "filename=" + dockerfileName(job),
		"--output", "type=docker,name=" + job.GetImage(),
	}
	return withSecret(cmd, job, withToken), nil
}

// ensureDaemon makes sure the BuildKit container with the current settings
// runs and answers, and returns its ID.
func (r *Runner) ensureDaemon(ctx context.Context, settings *agentv1.BuilderSettings, log io.Writer) (string, error) {
	r.stopped = false
	cfg, err := r.daemonConfig(ctx, settings)
	if err != nil {
		return "", err
	}
	hash := cfg.Labels[labelSpecHash]
	containers, err := r.Docker.ListContainers(ctx, map[string]string{labelManaged: "true", LabelBuildKit: r.NodeID})
	if err != nil {
		return "", fmt.Errorf("list containers: %w", err)
	}
	var keep *docker.Container
	for _, c := range containers {
		if c.Labels[labelSpecHash] == hash && keep == nil {
			c := c
			keep = &c
			continue
		}
		// Older settings: replace it. The cache volume stays.
		if err := r.Docker.RemoveContainer(ctx, c.ID); err != nil {
			return "", fmt.Errorf("remove old BuildKit container: %w", err)
		}
		r.Log.Info("old BuildKit container removed", "container", shortID(c.ID))
	}

	var id string
	switch {
	case keep != nil && keep.Running():
		id = keep.ID
		if id == r.ready {
			return id, nil
		}
	case keep != nil:
		id = keep.ID
		if err := r.Docker.StartContainer(ctx, id); err != nil {
			return "", err
		}
	default:
		if err := r.ensureImage(ctx, log); err != nil {
			return "", err
		}
		if id, err = r.Docker.CreateContainer(ctx, r.Name, cfg); err != nil {
			return "", err
		}
		if err := r.Docker.StartContainer(ctx, id); err != nil {
			_ = r.Docker.RemoveContainer(ctx, id)
			return "", err
		}
		r.Log.Info("BuildKit started", "container", shortID(id), "image", r.Image,
			"cpus", float64(cfg.HostConfig.NanoCPUs)/1e9, "memory_bytes", cfg.HostConfig.Memory)
	}
	if err := r.waitReady(ctx, id); err != nil {
		return "", err
	}
	r.ready = id
	return id, nil
}

func (r *Runner) ensureImage(ctx context.Context, log io.Writer) error {
	ok, err := r.Docker.ImageExists(ctx, r.Image)
	if err != nil || ok {
		return err
	}
	fmt.Fprintf(log, "Pulling %s\n", r.Image)
	pullCtx := ctx
	if r.PullTimeout > 0 {
		var cancel context.CancelFunc
		pullCtx, cancel = context.WithTimeout(ctx, r.PullTimeout)
		defer cancel()
	}
	if err := r.Docker.PullImage(pullCtx, r.Image); err != nil {
		return fmt.Errorf("pull %s: %w", r.Image, err)
	}
	return nil
}

// waitReady waits until buildctl inside the container reaches the daemon.
func (r *Runner) waitReady(ctx context.Context, id string) error {
	deadline := time.Now().Add(r.ReadyTimeout)
	var last string
	for {
		var out strings.Builder
		code, err := r.Docker.Exec(ctx, id, []string{"buildctl", "debug", "workers"}, nil, io.Discard, &out)
		if err == nil && code == 0 {
			return nil
		}
		if err != nil {
			last = err.Error()
		} else {
			last = strings.TrimSpace(out.String())
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("BuildKit did not answer within %s: %s", r.ReadyTimeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// daemonConfig is the BuildKit container. Its limits cap every build.
func (r *Runner) daemonConfig(ctx context.Context, settings *agentv1.BuilderSettings) (docker.ContainerConfig, error) {
	cpuMillis, memory := settings.GetCpuMillis(), settings.GetMemoryBytes()
	if cpuMillis == 0 || memory == 0 {
		if r.info == nil {
			info, err := r.Docker.Info(ctx)
			if err != nil {
				return docker.ContainerConfig{}, fmt.Errorf("read the server's size: %w", err)
			}
			r.info = &info
		}
		if cpuMillis == 0 {
			cpuMillis = max(1000, int64(r.info.NCPU)*1000/2)
		}
		if memory == 0 {
			memory = r.info.MemTotal / 2
		}
	}
	mounts := []docker.Mount{{Type: "volume", Source: r.Volume, Target: "/var/lib/buildkit"}}
	if r.SourceDir != "" {
		// Docker refuses to bind a directory that does not exist.
		if err := os.MkdirAll(r.SourceDir, 0o755); err != nil {
			return docker.ContainerConfig{}, fmt.Errorf("make the uploaded sources' directory: %w", err)
		}
		mounts = append(mounts, docker.Mount{Type: "bind", Source: r.SourceDir, Target: sourceMount, ReadOnly: true})
	}
	if r.ConfigDir != "" {
		if err := os.MkdirAll(r.ConfigDir, 0o755); err != nil {
			return docker.ContainerConfig{}, fmt.Errorf("make BuildKit's configuration directory: %w", err)
		}
		if err := fileutil.WriteAtomic(filepath.Join(r.ConfigDir, "buildkitd.toml"), []byte(r.daemonTOML()), 0o644); err != nil {
			return docker.ContainerConfig{}, fmt.Errorf("write BuildKit's configuration: %w", err)
		}
		mounts = append(mounts, docker.Mount{Type: "bind", Source: r.ConfigDir, Target: configMount, ReadOnly: true})
	}
	cfg := docker.ContainerConfig{
		Image:  workload.NormalizeImage(r.Image),
		Labels: map[string]string{labelManaged: "true", LabelBuildKit: r.NodeID},
		HostConfig: docker.HostConfig{
			Privileged:    true,
			Mounts:        mounts,
			RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"},
			NanoCPUs:      cpuMillis * 1_000_000,
			Memory:        memory,
			// A build can run again: when the server runs out of memory,
			// it goes before any app does.
			OomScoreAdj: 900,
		},
	}
	raw, _ := json.Marshal(cfg)
	if r.ConfigDir != "" {
		// A new configuration needs a new daemon: buildkitd reads it once.
		raw = append(raw, r.daemonTOML()...)
	}
	sum := sha256.Sum256(append([]byte("dokforge.buildkit.v1\n"), raw...))
	cfg.Labels[labelSpecHash] = hex.EncodeToString(sum[:])
	return cfg, nil
}

// daemonTOML is what buildkitd.toml says.
func (r *Runner) daemonTOML() string {
	if r.hubMirror == "" {
		return daemonTOML
	}
	return daemonTOML + fmt.Sprintf("\n[registry.\"docker.io\"]\n  mirrors = [%q]\n", r.hubMirror)
}

// stopDaemon removes the BuildKit container on a node that is no longer a
// builder. The cache volume stays.
func (r *Runner) stopDaemon(ctx context.Context) {
	if r.stopped {
		return
	}
	containers, err := r.Docker.ListContainers(ctx, map[string]string{labelManaged: "true", LabelBuildKit: r.NodeID})
	if err != nil {
		r.Log.Warn("list BuildKit containers", "err", err)
		return
	}
	for _, c := range containers {
		if err := r.Docker.RemoveContainer(ctx, c.ID); err != nil {
			r.Log.Warn("remove BuildKit container", "container", shortID(c.ID), "err", err)
			return
		}
		r.Log.Info("BuildKit removed: this server is no longer a builder", "container", shortID(c.ID))
	}
	r.ready = ""
	r.stopped = true
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// logTail keeps the end of a build log and counts the whole. Secrets given
// to hide are blanked out before anything is kept: the log is then held a
// line at a time, so a value split between two writes is still found.
type logTail struct {
	mu      sync.Mutex
	buf     []byte
	size    uint64
	max     int
	masker  *strings.Replacer
	longest int
	pending []byte
}

// masked stands for a secret in a build log.
const masked = "********"

// maxPending is the longest line held back for masking.
const maxPending = 64 << 10

func newLogTail(max int) *logTail { return &logTail{max: max} }

// hide blanks out values, longest first, in all that is written after.
func (t *logTail) hide(values []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(values) == 0 {
		return
	}
	pairs := make([]string, 0, 2*len(values))
	for _, v := range values {
		pairs = append(pairs, v, masked)
		t.longest = max(t.longest, len(v))
	}
	t.masker = strings.NewReplacer(pairs...)
}

// redact blanks out the hidden values in s.
func (t *logTail) redact(s string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.masker == nil {
		return s
	}
	return t.masker.Replace(s)
}

func (t *logTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.masker == nil {
		t.keep(p)
		return len(p), nil
	}
	t.pending = append(t.pending, p...)
	if i := bytes.LastIndexByte(t.pending, '\n'); i >= 0 {
		t.keep([]byte(t.masker.Replace(string(t.pending[:i+1]))))
		t.pending = append(t.pending[:0], t.pending[i+1:]...)
	}
	// A line too long to hold: keep all but what may start a secret.
	if len(t.pending) > maxPending+t.longest {
		out := t.masker.Replace(string(t.pending))
		cut := len(out) - t.longest
		t.keep([]byte(out[:cut]))
		t.pending = append(t.pending[:0], out[cut:]...)
	}
	return len(p), nil
}

// flush keeps a last line that has no line break.
func (t *logTail) flush() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.pending) > 0 {
		t.keep([]byte(t.masker.Replace(string(t.pending))))
		t.pending = t.pending[:0]
	}
}

func (t *logTail) keep(p []byte) {
	t.size += uint64(len(p))
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
}

// snapshot returns the tail, as valid UTF-8, and the size of the whole log.
func (t *logTail) snapshot() (string, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.buf
	if len(b) > t.max {
		b = b[len(b)-t.max:]
	}
	return strings.ToValidUTF8(string(b), ""), t.size
}
