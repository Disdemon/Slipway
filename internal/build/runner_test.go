package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
)

// fakeDocker runs buildctl through a handler and keeps containers and
// images in memory.
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]docker.Container
	configs    map[string]docker.ContainerConfig
	images     map[string]bool
	nextID     int
	execs      [][]string
	envs       [][]string
	loaded     []string
	pushed     []string
	// files are the BuildKit container's files that builds write and read.
	files map[string]string
	// prepared is the builder a prepare step picks; plan is its Railpack
	// plan.
	prepared, plan, info string
	// prepareFails, if set, is the error the prepare step fails with.
	prepareFails string
	// prepareFailures is how often it fails so; 0 means every time.
	prepareFailures int
	// rewrites are the files written over with "> $F".
	rewrites []string
	scripts  []string
	// buildctl handles a build command: what it writes and its exit code.
	buildctl func(cmd []string, stdout, stderr io.Writer) int
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{
		containers: map[string]docker.Container{},
		configs:    map[string]docker.ContainerConfig{},
		images:     map[string]bool{},
		files:      map[string]string{},
		prepared:   "dockerfile",
		buildctl: func(cmd []string, stdout, stderr io.Writer) int {
			fmt.Fprintln(stderr, "#1 [internal] load build definition")
			fmt.Fprint(stdout, "TAR:"+outputName(cmd))
			fmt.Fprintln(stderr, "#9 DONE 0.1s")
			return 0
		},
	}
}

func outputName(cmd []string) string {
	for i, a := range cmd {
		if a == "--output" {
			return strings.TrimPrefix(cmd[i+1], "type=docker,name=")
		}
	}
	return ""
}

func (f *fakeDocker) ListContainers(_ context.Context, labels map[string]string) ([]docker.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []docker.Container
	for _, c := range f.containers {
		match := true
		for k, v := range labels {
			if c.Labels[k] != v {
				match = false
			}
		}
		if match {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeDocker) ImageExists(_ context.Context, ref string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[ref], nil
}

func (f *fakeDocker) PullImage(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images[ref] = true
	return nil
}

func (f *fakeDocker) CreateContainer(_ context.Context, name string, cfg docker.ContainerConfig) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := fmt.Sprintf("bk%d", f.nextID)
	f.containers[id] = docker.Container{ID: id, Names: []string{"/" + name}, State: "created", Labels: cfg.Labels}
	f.configs[id] = cfg
	return id, nil
}

func (f *fakeDocker) StartContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[id]
	c.State = "running"
	f.containers[id] = c
	return nil
}

func (f *fakeDocker) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.containers, id)
	return nil
}

func (f *fakeDocker) Info(context.Context) (docker.Info, error) {
	return docker.Info{NCPU: 4, MemTotal: 8 << 30}, nil
}

func (f *fakeDocker) Exec(ctx context.Context, id string, cmd, env []string, stdout, stderr io.Writer) (int, error) {
	f.mu.Lock()
	f.execs = append(f.execs, cmd)
	f.envs = append(f.envs, env)
	running := f.containers[id].State == "running"
	handler := f.buildctl
	f.mu.Unlock()
	if !running {
		return -1, errors.New("container is not running")
	}
	if len(cmd) > 1 && cmd[1] == "debug" {
		return 0, nil
	}
	switch cmd[0] {
	case "sh":
		f.shell(cmd[2], env)
		return 0, nil
	case "cat":
		f.mu.Lock()
		content, ok := f.files[cmd[1]]
		f.mu.Unlock()
		if !ok {
			fmt.Fprintf(stderr, "cat: can't open '%s': No such file or directory", cmd[1])
			return 1, nil
		}
		fmt.Fprint(stdout, content)
		return 0, nil
	}
	for i, a := range cmd {
		if dest, ok := strings.CutPrefix(a, "type=local,dest="); ok && i > 0 && cmd[i-1] == "--output" {
			fmt.Fprintln(stderr, "#4 [plan 2/2] RUN mkdir /out")
			f.mu.Lock()
			if f.prepareFails != "" {
				fmt.Fprintln(stderr, f.prepareFails)
				if f.prepareFailures--; f.prepareFailures == 0 {
					f.prepareFails = ""
				}
				f.mu.Unlock()
				return 1, nil
			}
			f.files[dest+"/plan/method"] = f.prepared + "\n"
			if f.prepared == "railpack" {
				f.files[dest+"/plan/railpack-plan.json"] = f.plan
				if f.info != "" {
					f.files[dest+"/plan/railpack-info.json"] = f.info
				}
			}
			f.mu.Unlock()
			return 0, ctx.Err()
		}
	}
	return handler(cmd, stdout, stderr), ctx.Err()
}

// shell runs the scripts the runner uses on the fake's files.
func (f *fakeDocker) shell(script string, env []string) {
	vars := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		vars[k] = v
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scripts = append(f.scripts, script)
	if script == `rm -rf "$D"` {
		delete(f.files, vars["D"]+"/config.json")
	}
	if strings.HasPrefix(script, `rm -rf "$W"`) {
		for p := range f.files {
			if strings.HasPrefix(p, vars["W"]+"/") {
				delete(f.files, p)
			}
		}
	}
	switch {
	case strings.Contains(script, `> "$D/config.json"`):
		f.files[vars["D"]+"/config.json"] = vars["C"]
	case strings.Contains(script, `"$W/prepare/Dockerfile"`):
		f.files[vars["W"]+"/prepare/Dockerfile"] = vars["CONTENT"]
	case strings.Contains(script, `> "$F"`):
		f.files[vars["F"]] = vars["CONTENT"]
		f.rewrites = append(f.rewrites, vars["F"]+": "+vars["CONTENT"])
	}
}

func (f *fakeDocker) LoadImage(_ context.Context, r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	name, ok := strings.CutPrefix(string(raw), "TAR:")
	if !ok {
		return errors.New("unexpected EOF")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images[name] = true
	f.loaded = append(f.loaded, name)
	return nil
}

func (f *fakeDocker) TagImage(_ context.Context, source, target string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.images[source] {
		return docker.ErrNotFound
	}
	f.images[target] = true
	return nil
}

func (f *fakeDocker) PushImage(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.images[ref] {
		return docker.ErrNotFound
	}
	f.pushed = append(f.pushed, ref)
	return nil
}

func (f *fakeDocker) RemoveImage(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.images, ref)
	return nil
}

type harness struct {
	docker   *fakeDocker
	runner   *Runner
	mu       sync.Mutex
	ds       *agentv1.DesiredState
	changed  chan struct{}
	statuses []*agentv1.BuildStatus
}

func newHarness(t *testing.T) *harness {
	h := &harness{docker: newFakeDocker(), changed: make(chan struct{})}
	h.runner = &Runner{
		Docker:  h.docker,
		NodeID:  "node-1",
		Current: func() *agentv1.DesiredState { h.mu.Lock(); defer h.mu.Unlock(); return h.ds },
		Changed: func() <-chan struct{} { h.mu.Lock(); defer h.mu.Unlock(); return h.changed },
		OnStatus: func(st []*agentv1.BuildStatus) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.statuses = st
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return h
}

func (h *harness) set(ds *agentv1.DesiredState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ds = ds
	close(h.changed)
	h.changed = make(chan struct{})
}

func (h *harness) status(t *testing.T, number uint64) *agentv1.BuildStatus {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, st := range h.statuses {
		if st.GetNumber() == number {
			return st
		}
	}
	return nil
}

func job(number uint64) *agentv1.Build {
	return &agentv1.Build{
		Workload:   "default-web",
		Number:     number,
		Repository: "https://github.com/acme/web.git",
		Commit:     "0123456789abcdef0123456789abcdef01234567",
		Dockerfile: "deploy/Dockerfile",
		Context:    "site",
		Builder:    "dockerfile",
		Image:      fmt.Sprintf("slipway.local/default-web:b%d-0123456789ab", number),
	}
}

func TestBuildSucceedsAndLoadsTheImage(t *testing.T) {
	h := newHarness(t)
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(1), job(2)}})
	if !h.runner.Pass(context.Background()) {
		t.Fatal("no build ran")
	}

	st := h.status(t, 1)
	if st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
		t.Fatalf("build 1 = %v %q", st.GetState(), st.GetMessage())
	}
	if !strings.Contains(st.GetLogTail(), "#9 DONE") || !strings.Contains(st.GetLogTail(), "Built slipway.local/default-web:b1") ||
		st.GetLogSize() != uint64(len(st.GetLogTail())) {
		t.Fatalf("log %d bytes: %q", st.GetLogSize(), st.GetLogTail())
	}
	if got := h.status(t, 2).GetState(); got != agentv1.BuildState_BUILD_STATE_QUEUED {
		t.Fatalf("build 2 = %v, want queued", got)
	}
	if len(h.docker.loaded) != 1 || h.docker.loaded[0] != job(1).Image {
		t.Fatalf("loaded %v", h.docker.loaded)
	}

	// One privileged BuildKit container, capped at half the machine.
	if len(h.docker.configs) != 1 {
		t.Fatalf("containers: %v", h.docker.configs)
	}
	for _, cfg := range h.docker.configs {
		hc := cfg.HostConfig
		if !hc.Privileged || hc.NanoCPUs != 2e9 || hc.Memory != 4<<30 || cfg.Image != DefaultImage ||
			len(hc.Mounts) != 1 || hc.Mounts[0].Source != DefaultVolume {
			t.Fatalf("BuildKit container: %+v", cfg)
		}
	}
	var build []string
	for _, c := range h.docker.execs {
		if c[1] == "build" {
			build = c
		}
	}
	want := "buildctl build --progress=plain --frontend=dockerfile.v0 " +
		"--opt context=https://github.com/acme/web.git#0123456789abcdef0123456789abcdef01234567:site " +
		"--opt filename=deploy/Dockerfile --output type=docker,name=slipway.local/default-web:b1-0123456789ab"
	if strings.Join(build, " ") != want {
		t.Fatalf("buildctl:\n got %s\nwant %s", strings.Join(build, " "), want)
	}

	// The next pass builds 2 on the same daemon.
	h.runner.Pass(context.Background())
	if h.status(t, 2).GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || h.docker.nextID != 1 {
		t.Fatalf("build 2 = %v, containers created %d", h.status(t, 2).GetState(), h.docker.nextID)
	}
	// Nothing left to build.
	if h.runner.Pass(context.Background()) {
		t.Fatal("a finished build ran again")
	}
}

func TestBuildIsPushedToTheRegistry(t *testing.T) {
	h := newHarness(t)
	h.runner.Registry = func() string { return "10.240.0.1:5443" }
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(1)}})
	h.runner.Pass(context.Background())
	st := h.status(t, 1)
	if st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || !strings.Contains(st.GetLogTail(), "Pushing 10.240.0.1:5443/default-web:b1-") {
		t.Fatalf("build = %v %q\n%s", st.GetState(), st.GetMessage(), st.GetLogTail())
	}
	if len(h.docker.pushed) != 1 || h.docker.pushed[0] != "10.240.0.1:5443/default-web:b1-0123456789ab" {
		t.Fatalf("pushed %v", h.docker.pushed)
	}
	// The local name stays; the registry's goes.
	if !h.docker.images[job(1).Image] || h.docker.images[h.docker.pushed[0]] {
		t.Fatalf("images %v", h.docker.images)
	}
}

func TestBuildFailureUsesBuildKitsError(t *testing.T) {
	h := newHarness(t)
	h.docker.buildctl = func(_ []string, _, stderr io.Writer) int {
		fmt.Fprintln(stderr, "#5 ERROR: process \"/bin/sh -c make\" did not complete successfully: exit code: 2")
		fmt.Fprintln(stderr, "error: failed to solve: process \"/bin/sh -c make\" did not complete successfully: exit code: 2")
		return 1
	}
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{CpuMillis: 1500, MemoryBytes: 1 << 30}, Builds: []*agentv1.Build{job(1)}})
	h.runner.Pass(context.Background())

	st := h.status(t, 1)
	if st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED ||
		st.GetMessage() != `failed to solve: process "/bin/sh -c make" did not complete successfully: exit code: 2` {
		t.Fatalf("status %v %q", st.GetState(), st.GetMessage())
	}
	if !strings.Contains(st.GetLogTail(), "Build failed:") {
		t.Fatalf("log: %q", st.GetLogTail())
	}
	for _, cfg := range h.docker.configs {
		if cfg.HostConfig.NanoCPUs != 1.5e9 || cfg.HostConfig.Memory != 1<<30 {
			t.Fatalf("limits: %+v", cfg.HostConfig)
		}
	}
	if len(h.docker.loaded) != 0 {
		t.Fatalf("loaded %v", h.docker.loaded)
	}
}

func TestPrivateRepositoryGetsItsToken(t *testing.T) {
	h := newHarness(t)
	var asked []string
	h.runner.Secrets = func(_ context.Context, workload string, number uint64) (*agentv1.GetBuildSecretsResponse, error) {
		asked = append(asked, fmt.Sprintf("%s#%d", workload, number))
		return &agentv1.GetBuildSecretsResponse{GitToken: "ghp_secret"}, nil
	}
	j := job(1)
	j.Private = true
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
	h.runner.Pass(context.Background())

	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
		t.Fatalf("status %v %q", st.GetState(), st.GetMessage())
	}
	if len(asked) != 1 || asked[0] != "default-web#1" {
		t.Fatalf("asked %v", asked)
	}
	last := len(h.docker.execs) - 1
	if !strings.Contains(strings.Join(h.docker.execs[last], " "), "--secret id=GIT_AUTH_TOKEN.github.com,env=SLIPWAY_GIT_TOKEN") ||
		len(h.docker.envs[last]) != 1 || h.docker.envs[last][0] != "SLIPWAY_GIT_TOKEN=ghp_secret" {
		t.Fatalf("exec %v env %v", h.docker.execs[last], h.docker.envs[last])
	}
	if strings.Contains(h.status(t, 1).GetLogTail(), "ghp_secret") {
		t.Fatal("the token is in the log")
	}

	// Without a way to get it, the build fails clearly.
	h2 := newHarness(t)
	h2.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
	h2.runner.Pass(context.Background())
	if st := h2.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "token") {
		t.Fatalf("status %v %q", st.GetState(), st.GetMessage())
	}
}

func TestBuildSignsInToRegistries(t *testing.T) {
	const dir = "/dev/shm/slipway-auth/default-web-1"
	start := func(buildctl func(cmd []string, stdout, stderr io.Writer) int) *harness {
		h := newHarness(t)
		h.runner.Secrets = func(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) {
			return &agentv1.GetBuildSecretsResponse{RegistryLogins: []*agentv1.RegistryLogin{{Address: "ghcr.io/acme", Username: "bot", Password: "ghp_secret"}}}, nil
		}
		j := job(1)
		j.RegistryLogins = true
		h.docker.buildctl = buildctl
		h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
		return h
	}
	var h *harness
	config := ""
	h = start(func(cmd []string, stdout, stderr io.Writer) int {
		h.docker.mu.Lock()
		config = h.docker.files[dir+"/config.json"]
		if env := h.docker.envs[len(h.docker.envs)-1]; !slices.Contains(env, "DOCKER_CONFIG="+dir) {
			t.Errorf("env %v", env)
		}
		h.docker.mu.Unlock()
		fmt.Fprintln(stderr, "#1 a step prints ghp_secret")
		fmt.Fprint(stdout, "TAR:"+outputName(cmd))
		return 0
	})
	h.runner.Pass(context.Background())
	st := h.status(t, 1)
	if st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || strings.Contains(st.GetLogTail(), "ghp_secret") ||
		!strings.Contains(st.GetLogTail(), "Signing in for ghcr.io/acme") {
		t.Fatalf("status %v %q, log %q", st.GetState(), st.GetMessage(), st.GetLogTail())
	}
	if config != `{"auths":{"ghcr.io":{"auth":"Ym90OmdocF9zZWNyZXQ="}}}` {
		t.Fatalf("config %q", config)
	}
	if _, left := h.docker.files[dir+"/config.json"]; left {
		t.Fatal("the sign-in is still there after the build")
	}

	// A base image it does not get is explained.
	h = start(func(_ []string, _, stderr io.Writer) int {
		fmt.Fprintln(stderr, "error: failed to solve: ghcr.io/acme/base:1: failed to resolve source metadata for ghcr.io/acme/base:1: unexpected status: 403 Forbidden")
		return 1
	})
	h.runner.Pass(context.Background())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "Settings → Registries") {
		t.Fatalf("status %v %q", st.GetState(), st.GetMessage())
	}
	if _, left := h.docker.files[dir+"/config.json"]; left {
		t.Fatal("the sign-in is still there after a failed build")
	}
}

func TestCanceledBuildStopsAndIsForgotten(t *testing.T) {
	h := newHarness(t)
	started := make(chan struct{})
	succeed := h.docker.buildctl
	h.docker.buildctl = func(cmd []string, stdout, stderr io.Writer) int {
		if !strings.Contains(outputName(cmd), ":b1-") {
			return succeed(cmd, stdout, stderr)
		}
		// Wait for the build to leave the desired state, watching from
		// before the test is told to remove it.
		changed := h.runner.Changed()
		close(started)
		<-changed
		return 1
	}
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(1)}})
	done := make(chan struct{})
	go func() {
		h.runner.Pass(context.Background())
		close(done)
	}()
	<-started
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(2)}})
	<-done

	if st := h.status(t, 1); st.GetState() == agentv1.BuildState_BUILD_STATE_FAILED {
		t.Fatalf("a canceled build was reported failed: %q", st.GetMessage())
	}
	h.runner.Pass(context.Background())
	if h.status(t, 1) != nil || h.status(t, 2).GetState() == agentv1.BuildState_BUILD_STATE_QUEUED {
		t.Fatalf("statuses: %v", h.statuses)
	}
}

func TestNotABuilderRemovesBuildKit(t *testing.T) {
	h := newHarness(t)
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(1)}})
	h.runner.Pass(context.Background())
	if len(h.docker.containers) != 1 {
		t.Fatalf("containers %v", h.docker.containers)
	}
	h.set(&agentv1.DesiredState{})
	h.runner.Pass(context.Background())
	if len(h.docker.containers) != 0 || len(h.statuses) != 0 {
		t.Fatalf("containers %v, statuses %v", h.docker.containers, h.statuses)
	}
}

func TestChangedLimitsReplaceTheDaemon(t *testing.T) {
	h := newHarness(t)
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{CpuMillis: 1000}, Builds: []*agentv1.Build{job(1)}})
	h.runner.Pass(context.Background())
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{CpuMillis: 2000}, Builds: []*agentv1.Build{job(2)}})
	h.runner.Pass(context.Background())
	if len(h.docker.containers) != 1 || h.docker.nextID != 2 {
		t.Fatalf("containers %v, created %d", h.docker.containers, h.docker.nextID)
	}
	for id := range h.docker.containers {
		if h.docker.configs[id].HostConfig.NanoCPUs != 2e9 {
			t.Fatalf("limits %+v", h.docker.configs[id].HostConfig)
		}
	}
}

func TestBuildctlCommandRejectsOtherSchemes(t *testing.T) {
	j := job(1)
	j.Repository = "ssh://git@github.com/acme/web.git"
	if _, err := buildctlCommand(j, false); err == nil {
		t.Fatal("an ssh URL was accepted")
	}
	j = job(1)
	j.Context, j.Dockerfile = ".", ""
	cmd, err := buildctlCommand(j, false)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmd, " ")
	if !strings.Contains(joined, "#0123456789abcdef0123456789abcdef01234567 ") || !strings.Contains(joined, "filename=Dockerfile") {
		t.Fatalf("cmd %s", joined)
	}
}

func TestLogTailKeepsTheEnd(t *testing.T) {
	l := newLogTail(10)
	for i := 0; i < 30; i++ {
		fmt.Fprintf(l, "%d", i%10)
	}
	tail, size := l.snapshot()
	if size != 30 || tail != "0123456789" {
		t.Fatalf("tail %q size %d", tail, size)
	}
	l = newLogTail(4)
	_, _ = l.Write([]byte("abé")) // é is two bytes; the tail cuts into it
	_, _ = l.Write([]byte("cd"))
	if tail, _ := l.snapshot(); tail != "cd" && tail != "écd"[1:] {
		if strings.ContainsRune(tail, '�') {
			t.Fatalf("invalid UTF-8 kept: %q", tail)
		}
	}
}

func autoJob(number uint64) *agentv1.Build {
	j := job(number)
	j.Builder, j.Dockerfile, j.Private = "", "Dockerfile", true
	return j
}

func TestBuildWithoutADockerfileUsesRailpack(t *testing.T) {
	h := newHarness(t)
	h.runner.Arch = "amd64"
	h.runner.Secrets = tokenOnly
	h.docker.prepared = "railpack"
	h.docker.plan = `{"steps":[{"name":"install"}],"deploy":{"startCommand":"node server.js","variables":{"NODE_ENV":"production"}}}`
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{autoJob(1)}})
	h.runner.Pass(context.Background())

	st := h.status(t, 1)
	if st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || !strings.Contains(st.GetLogTail(), "No Dockerfile here: building with Railpack") {
		t.Fatalf("build = %v %q\n%s", st.GetState(), st.GetMessage(), st.GetLogTail())
	}
	var builds []string
	var envs [][]string
	for i, c := range h.docker.execs {
		if len(c) > 1 && c[1] == "build" {
			builds = append(builds, strings.Join(c, " "))
			envs = append(envs, h.docker.envs[i])
		}
	}
	work := "/tmp/slipway-builds/default-web-1"
	want := []string{
		"buildctl build --progress=plain --frontend=dockerfile.v0 --local context=" + work + "/prepare --local dockerfile=" + work + "/prepare " +
			"--opt context:src=https://github.com/acme/web.git#0123456789abcdef0123456789abcdef01234567:site " +
			"--opt build-arg:SLIPWAY_BUILDER= --opt build-arg:SLIPWAY_DOCKERFILE=Dockerfile --output type=local,dest=" + work + "/out " +
			"--secret id=GIT_AUTH_TOKEN.github.com,env=" + tokenEnv,
		"buildctl build --progress=plain --frontend=gateway.v0 --opt source=" + RailpackFrontend +
			" --local context=" + work + "/out/src --local dockerfile=" + work + "/out/plan" +
			" --opt build-arg:cache-key=default-web --output type=docker,name=" + job(1).Image,
	}
	if !slices.Equal(builds, want) {
		t.Fatalf("buildctl:\n got %q\nwant %q", builds, want)
	}
	// Only the fetch sees the token.
	if len(envs[0]) != 1 || len(envs[1]) != 0 {
		t.Fatalf("envs %q", envs)
	}
	if len(h.docker.loaded) != 1 || h.docker.loaded[0] != job(1).Image {
		t.Fatalf("loaded %v", h.docker.loaded)
	}
	// The image listens on PORT 80 unless the app says otherwise.
	if len(h.docker.rewrites) != 1 || !strings.HasPrefix(h.docker.rewrites[0], work+"/out/plan/railpack-plan.json: ") ||
		!strings.Contains(h.docker.rewrites[0], `"variables":{"NODE_ENV":"production","PORT":"80"}`) {
		t.Fatalf("plan rewrites %q", h.docker.rewrites)
	}
	// The work directory is gone afterwards.
	if !slices.Contains(h.docker.scripts, `rm -rf "$W"`) || len(h.docker.files) != 0 {
		t.Fatalf("scripts %q, files left %v", h.docker.scripts, h.docker.files)
	}
}

func TestBuildSaysWhichWebsiteItFound(t *testing.T) {
	for info, want := range map[string]*agentv1.FoundSite{
		`{"success":true,"metadata":{"staticOutputDir":"/app/dist","staticFramework":"vite","staticAssetsDir":"assets","staticIndexFallback":"true"}}`: {
			Folder: "/app/dist", Framework: "vite", Assets: "assets", Index: true},
		`{"metadata":{"staticOutputDir":"/app","staticFramework":"","staticAssetsDir":"","staticIndexFallback":"false"}}`: {Folder: "/app"},
		`{"metadata":{"nodeRuntime":"next"}}`: nil, `{"metadata":{"staticOutputDir":"/"}}`: nil, `{"metadata":{"staticOutputDir":"dist"}}`: nil,
		"": nil, "not json": nil,
	} {
		h := newHarness(t)
		h.runner.Arch, h.docker.prepared, h.docker.plan, h.docker.info = "amd64", "railpack", `{"deploy":{}}`, info
		j := autoJob(1)
		j.Private = false
		h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
		h.runner.Pass(context.Background())
		if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || !proto.Equal(st.GetSite(), want) {
			t.Errorf("%s: %v %v", info, st.GetState(), st.GetSite())
		}
	}
}

func TestBuildWithADockerfileStillUsesIt(t *testing.T) {
	h := newHarness(t)
	h.runner.Arch = "arm64"
	h.runner.Secrets = tokenOnly
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{autoJob(1)}})
	h.runner.Pass(context.Background())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || strings.Contains(st.GetLogTail(), "Railpack") {
		t.Fatalf("build = %v %q\n%s", st.GetState(), st.GetMessage(), st.GetLogTail())
	}
	last := h.docker.execs[len(h.docker.execs)-1]
	for _, c := range h.docker.execs {
		if len(c) > 1 && c[1] == "build" {
			last = c
		}
	}
	if got := strings.Join(last, " "); !strings.Contains(got, "--frontend=dockerfile.v0 --opt context=https://") ||
		!strings.Contains(got, "--secret id=GIT_AUTH_TOKEN.github.com") {
		t.Fatalf("last build %s", got)
	}
}

func TestRailpackPlanThatFailsExplainsItself(t *testing.T) {
	h := newHarness(t)
	h.runner.Arch = "amd64"
	h.docker.prepareFails = `error: failed to solve: process "/bin/sh -c mkdir /out && if ...; else railpack prepare /app ...; fi" did not complete successfully: exit code: 1`
	j := autoJob(1)
	j.Builder, j.Private = "railpack", false
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
	h.runner.Pass(context.Background())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "Railpack found no way to build") {
		t.Fatalf("build = %v %q", st.GetState(), st.GetMessage())
	}
	if len(h.docker.loaded) != 0 || len(h.docker.files) != 0 {
		t.Fatalf("loaded %v, files left %v", h.docker.loaded, h.docker.files)
	}
}

func TestPlanFailures(t *testing.T) {
	failing := func(code int) string {
		return fmt.Sprintf(`error: failed to solve: process "/bin/sh -c mkdir /out && if ...; else railpack prepare /app ...; fi" did not complete successfully: exit code: %d`, code)
	}
	for _, c := range []struct {
		name     string
		fails    string
		failures int
		prepares int
		want     string // "" for a build that succeeds
	}{
		{"nothing to build", failing(1), 0, 1, "found no way to build or start"},
		{"a download that broke once", failing(75), 1, 2, ""},
		{"a download that keeps breaking", failing(75), 0, 3, "could not fetch what it needs"},
		{"killed", failing(137), 0, 1, "exit code 137"},
		{"no such repository", "error: failed to solve: repository not found", 0, 1, "repository not found"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.runner.Arch, h.runner.RetryWait = "amd64", time.Millisecond
			h.docker.prepareFails, h.docker.prepareFailures = c.fails, c.failures
			j := autoJob(1)
			j.Private = false
			h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
			h.runner.Pass(context.Background())
			prepares := 0
			for _, cmd := range h.docker.execs {
				if strings.Contains(strings.Join(cmd, " "), "type=local,dest=") {
					prepares++
				}
			}
			st := h.status(t, 1)
			if prepares != c.prepares || (c.want == "") != (st.GetState() == agentv1.BuildState_BUILD_STATE_SUCCEEDED) || !strings.Contains(st.GetMessage(), c.want) {
				t.Fatalf("%d prepares, build = %v %q", prepares, st.GetState(), st.GetMessage())
			}
		})
	}
}

// A service with a start command needs none from Railpack.
func TestStartCommandLetsRailpackFindNone(t *testing.T) {
	for _, own := range []bool{false, true} {
		h := newHarness(t)
		h.runner.Arch = "amd64"
		j := autoJob(1)
		j.Private, j.StartCommand = false, own
		// The plan's Dockerfile is gone once the build ends.
		var df string
		h.docker.buildctl = func(_ []string, _, _ io.Writer) int {
			h.docker.mu.Lock()
			defer h.docker.mu.Unlock()
			for p, content := range h.docker.files {
				if strings.HasSuffix(p, "/prepare/Dockerfile") {
					df = content
				}
			}
			return 1
		}
		h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
		h.runner.Pass(context.Background())
		if !strings.Contains(df, "railpack prepare /app") || strings.Contains(df, "--error-missing-start") == own {
			t.Errorf("start command %v: the plan runs\n%s", own, df)
		}
	}
}

// A build that hangs must not hold up the ones behind it.
func TestBuildThatHangsIsStopped(t *testing.T) {
	h := newHarness(t)
	hang := make(chan struct{})
	succeed := h.docker.buildctl
	h.docker.buildctl = func(cmd []string, stdout, stderr io.Writer) int {
		if strings.Contains(outputName(cmd), ":b1-") {
			<-hang
			return 1
		}
		return succeed(cmd, stdout, stderr)
	}
	slow := job(1)
	slow.TimeoutSeconds = 1
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{slow, job(2)}})
	time.AfterFunc(1100*time.Millisecond, func() { close(hang) })
	h.runner.Pass(context.Background())
	st := h.status(t, 1)
	if st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "stopped after 1s") ||
		!strings.Contains(st.GetLogTail(), "stopped after 1s") {
		t.Fatalf("the build that hangs = %v %q", st.GetState(), st.GetMessage())
	}
	if !slices.Contains(h.docker.scripts, killScript) {
		t.Fatal("its command was left running")
	}
	h.runner.Pass(context.Background())
	if st := h.status(t, 2); st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
		t.Fatalf("the next build = %v %q", st.GetState(), st.GetMessage())
	}
}

func TestLimitText(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Hour: "1h", 90 * time.Minute: "1h30m", 30 * time.Minute: "30m", 10 * time.Second: "10s", 20 * time.Hour: "20h"} {
		if got := limitText(d); got != want {
			t.Errorf("limitText(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestWithPort(t *testing.T) {
	out, added, err := withPort([]byte(`{"steps":[{"name":"a"}],"deploy":{"startCommand":"x","inputs":[{"step":"a"}]}}`), 80)
	if err != nil || !added {
		t.Fatal(added, err)
	}
	var plan struct {
		Steps  []map[string]any `json:"steps"`
		Deploy struct {
			StartCmd  string            `json:"startCommand"`
			Inputs    []map[string]any  `json:"inputs"`
			Variables map[string]string `json:"variables"`
		} `json:"deploy"`
	}
	if err := json.Unmarshal(out, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Deploy.Variables["PORT"] != "80" || plan.Deploy.StartCmd != "x" || len(plan.Steps) != 1 || len(plan.Deploy.Inputs) != 1 {
		t.Fatalf("plan %s", out)
	}
	// The app's own PORT stays.
	in := []byte(`{"deploy":{"variables":{"PORT":"3000"}}}`)
	if out, added, err := withPort(in, 80); err != nil || added || string(out) != string(in) {
		t.Fatalf("%s %v %v", out, added, err)
	}
}

func TestPrepareDockerfilePinsRailpack(t *testing.T) {
	df, err := prepareDockerfile("amd64", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ADD --checksum=sha256:" + railpackReleases["amd64"].sha256 + " " +
			"https://github.com/railwayapp/railpack/releases/download/v" + RailpackVersion + "/railpack-v" + RailpackVersion + "-x86_64-unknown-linux-musl.tar.gz",
		"COPY --from=src . /app",
		"railpack prepare /app --plan-out /out/railpack-plan.json --info-out /out/railpack-info.json --error-missing-start",
	} {
		if !strings.Contains(df, want) {
			t.Errorf("Dockerfile lacks %q:\n%s", want, df)
		}
	}
	if _, err := prepareDockerfile("riscv64", nil, false); err == nil {
		t.Fatal("riscv64 has no Railpack build")
	}
}

func TestBuilderFor(t *testing.T) {
	for _, c := range []struct{ builder, dockerfile, want string }{
		{"", "", ""},
		{"", "Dockerfile", ""},
		{"", "deploy/Dockerfile", BuilderDockerfile},
		{BuilderRailpack, "deploy/Dockerfile", BuilderRailpack},
		{BuilderDockerfile, "Dockerfile", BuilderDockerfile},
	} {
		if got := builderFor(&agentv1.Build{Builder: c.builder, Dockerfile: c.dockerfile}); got != c.want {
			t.Errorf("builder %q, Dockerfile %q: %q, want %q", c.builder, c.dockerfile, got, c.want)
		}
	}
}

func TestDaemonConfigCapsTheBuildCache(t *testing.T) {
	dir := t.TempDir()
	settings := &agentv1.BuilderSettings{CpuMillis: 2000, MemoryBytes: 4 << 30}
	plain, err := (&Runner{Image: DefaultImage, Volume: DefaultVolume}).daemonConfig(context.Background(), settings)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{Image: DefaultImage, Volume: DefaultVolume, ConfigDir: dir}
	cfg, err := r.daemonConfig(context.Background(), settings)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "buildkitd.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `maxUsedSpace = "20%"`) || !strings.Contains(string(raw), "gc = true") {
		t.Errorf("buildkitd.toml = %s", raw)
	}
	if !slices.Contains(cfg.HostConfig.Mounts, docker.Mount{Type: "bind", Source: dir, Target: "/etc/buildkit", ReadOnly: true}) {
		t.Errorf("mounts = %+v", cfg.HostConfig.Mounts)
	}
	// Daemons started before the cap are replaced; the cache volume stays.
	if cfg.Labels[labelSpecHash] == plain.Labels[labelSpecHash] {
		t.Error("the spec hash does not change with the configuration")
	}
	if strings.Contains(string(raw), "mirrors") {
		t.Errorf("a server's BuildKit asks a mirror: %s", raw)
	}
	r.hubMirror = "mirror.example.com"
	if got := r.daemonTOML(); !strings.HasPrefix(got, daemonTOML) || !strings.HasSuffix(got, "\n[registry.\"docker.io\"]\n  mirrors = [\"mirror.example.com\"]\n") {
		t.Errorf("with a mirror, buildkitd.toml = %s", got)
	}
}
