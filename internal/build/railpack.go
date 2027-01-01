package build

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Builders a build can use. See docs/adr/0018-zero-config-builds.md.
const (
	BuilderDockerfile = "dockerfile"
	BuilderRailpack   = "railpack"
)

// Railpack, pinned: the CLI that writes the build plan and the BuildKit
// frontend that builds it come from the same release.
const (
	RailpackVersion  = "0.46.2"
	RailpackFrontend = "ghcr.io/railwayapp/railpack-frontend:v" + RailpackVersion
	// prepareBase is the image railpack prepare runs in.
	prepareBase = "alpine:3.22"
	// workRoot holds each build's source and plan, inside the BuildKit
	// container.
	workRoot = "/tmp/dokforge-builds"
	// defaultPort is the PORT a Railpack image listens on unless the
	// service sets its own: the port a domain routes to by default.
	defaultPort = 80
)

// railpackReleases are the Linux builds of the Railpack CLI, by GOARCH, with
// the SHA-256 the release publishes.
var railpackReleases = map[string]struct{ target, sha256 string }{
	"amd64": {"x86_64-unknown-linux-musl", "95342c705a29a0bed31108d03726dbdfb9d4e128464926e13430ce2cf3ebca6c"},
	"arm64": {"arm64-unknown-linux-musl", "0b78b33ae8c3331a8442a0956959dea3b5febda0de1525d8c088c7544c779984"},
}

// prepareDockerfile fetches the source, then, unless it has the Dockerfile
// and may use it, has Railpack write a build plan for it. Its output is
// /src, the source, and /plan, with "method" saying which builder to use
// and, for Railpack, railpack-plan.json. BuildKit caches every step, so the
// CLI is downloaded once and a commit is planned once. railpack-info.json says
// whether it is a website of files only; it is left out where the repository
// has rules of its own for serving it. The build variables
// named reach the plan step as secrets, which Railpack reads from its
// environment: the plan names them without their values. With ownStart the
// service has a start command, so an app Railpack finds none for is no error.
func prepareDockerfile(arch string, names []string, ownStart bool) (string, error) {
	rel, ok := railpackReleases[arch]
	if !ok {
		return "", fmt.Errorf("builds without a Dockerfile need an amd64 or arm64 server, not %s", arch)
	}
	url := fmt.Sprintf("https://github.com/railwayapp/railpack/releases/download/v%[1]s/railpack-v%[1]s-%[2]s.tar.gz",
		RailpackVersion, rel.target)
	var mounts, flags strings.Builder
	for _, n := range names {
		fmt.Fprintf(&mounts, "--mount=type=secret,id=%[1]s,env=%[1]s,required=true ", n)
		fmt.Fprintf(&flags, "--env %s ", n)
	}
	missing := " --error-missing-start"
	if ownStart {
		missing = ""
	}
	return `FROM ` + prepareBase + ` AS railpack
ADD --checksum=sha256:` + rel.sha256 + ` ` + url + ` /tmp/railpack.tar.gz
RUN mkdir /tmp/railpack && tar -xzf /tmp/railpack.tar.gz -C /tmp/railpack \
 && install -m 0755 "$(find /tmp/railpack -type f -name railpack | head -n 1)" /usr/local/bin/railpack \
 && rm -rf /tmp/railpack /tmp/railpack.tar.gz

FROM railpack AS plan
ARG DOKFORGE_BUILDER
ARG DOKFORGE_DOCKERFILE
ARG DOKFORGE_VARIABLES
COPY --from=src . /app
RUN ` + mounts.String() + `mkdir /out \
 && if [ "$DOKFORGE_BUILDER" != ` + BuilderRailpack + ` ] && [ -f "/app/$DOKFORGE_DOCKERFILE" ]; then echo ` + BuilderDockerfile + ` > /out/method; \
    else railpack prepare /app ` + flags.String() + `--plan-out /out/railpack-plan.json --info-out /out/railpack-info.json` + missing + ` && echo ` + BuilderRailpack + ` > /out/method; fi \
 && if [ -e /app/Caddyfile ] || [ -e /app/Caddyfile.template ]; then rm -f /out/railpack-info.json; fi

FROM scratch
COPY --from=plan /out /plan
COPY --from=src . /src
`, nil
}

// workDir is where a build's source and plan go in the BuildKit container.
func workDir(job *agentv1.Build) string {
	return fmt.Sprintf("%s/%s-%d", workRoot, job.GetWorkload(), job.GetNumber())
}

// gitSource is the build context BuildKit fetches: the repository at the
// commit, in the context directory.
func gitSource(job *agentv1.Build) string {
	source := job.GetRepository() + "#" + job.GetCommit()
	if c := strings.Trim(job.GetContext(), "/"); c != "" && c != "." {
		source += ":" + c
	}
	return source
}

// prepareCommand fetches the repository into work and plans it. With a
// local directory, it plans the source there instead.
func prepareCommand(job *agentv1.Build, work, local string, vars buildVars, withToken bool) []string {
	src := []string{"--opt", "context:src=" + gitSource(job)}
	if local != "" {
		src = []string{"--opt", "context:src=local:src", "--local", "src=" + local}
	}
	cmd := []string{
		"buildctl", "build",
		"--progress=plain",
		"--frontend=dockerfile.v0",
		"--local", "context=" + work + "/prepare",
		"--local", "dockerfile=" + work + "/prepare",
	}
	cmd = append(cmd, src...)
	cmd = append(cmd,
		"--opt", "build-arg:DOKFORGE_BUILDER="+job.GetBuilder(),
		"--opt", "build-arg:DOKFORGE_DOCKERFILE="+dockerfileName(job),
		"--output", "type=local,dest="+work+"/out",
	)
	if vars.key != "" {
		cmd = append(cmd, "--opt", "build-arg:DOKFORGE_VARIABLES="+vars.key)
	}
	return withSecret(append(cmd, vars.secretFlags()...), job, withToken)
}

// railpackCommand builds the planned source with Railpack's frontend.
func railpackCommand(job *agentv1.Build, work string, vars buildVars) []string {
	cmd := []string{
		"buildctl", "build",
		"--progress=plain",
		"--frontend=gateway.v0",
		"--opt", "source=" + RailpackFrontend,
		"--local", "context=" + work + "/out/src",
		"--local", "dockerfile=" + work + "/out/plan",
		// Cache mounts, such as node_modules, are kept per service.
		"--opt", "build-arg:cache-key=" + job.GetWorkload(),
		"--output", "type=docker,name=" + job.GetImage(),
	}
	if vars.key != "" {
		// Railpack's steps are cached by this, not by the values.
		cmd = append(cmd, "--opt", "build-arg:secrets-hash="+vars.key)
	}
	return append(cmd, vars.secretFlags()...)
}

// prepare fetches and plans a build that may not use its Dockerfile, and
// says which builder it uses.
func (r *Runner) prepare(ctx context.Context, daemon string, job *agentv1.Build, work string, vars buildVars, env []string, withToken bool, log *logTail) (string, *agentv1.FoundSite, error) {
	return r.plan(ctx, daemon, job, work, "", vars, env, withToken, log)
}

// prepareLocal is prepare for source already in the BuildKit container.
func (r *Runner) prepareLocal(ctx context.Context, daemon string, job *agentv1.Build, work, local string, vars buildVars, log *logTail) (string, *agentv1.FoundSite, error) {
	return r.plan(ctx, daemon, job, work, local, vars, vars.env(), false, log)
}

// planTries is how often a plan is tried when Railpack says that what stopped
// it may pass, such as a download that broke.
const planTries = 3

// railpackPassing is Railpack's exit code for such a failure.
const railpackPassing = "75"

var exitCodeRe = regexp.MustCompile(`exit code: (\d+)`)

// planFailure explains a plan step that failed, and says whether trying again
// may help.
func planFailure(err error) (_ error, passing bool) {
	if !strings.Contains(err.Error(), "railpack prepare") {
		return err, false
	}
	code := ""
	if m := exitCodeRe.FindAllStringSubmatch(err.Error(), -1); m != nil {
		code = m[len(m)-1][1]
	}
	switch code {
	case "1":
		return errors.New("Railpack found no way to build or start this repository: see the build log, then set a start command or add a Dockerfile"), false
	case railpackPassing:
		return errors.New("Railpack could not fetch what it needs to plan the build. This is most often a network fault that passes: see the build log, then build again"), true
	}
	return fmt.Errorf("Railpack stopped before it had a plan for this repository (exit code %s): see the build log, then build again", cmp.Or(code, "unknown")), false
}

func (r *Runner) plan(ctx context.Context, daemon string, job *agentv1.Build, work, local string, vars buildVars, env []string, withToken bool, log *logTail) (string, *agentv1.FoundSite, error) {
	var names []string
	for _, v := range vars.all {
		names = append(names, v.GetName())
	}
	df, err := prepareDockerfile(r.arch(), names, job.GetStartCommand())
	if err != nil {
		return "", nil, err
	}
	if err := r.shell(ctx, daemon, `rm -rf "$W" && mkdir -p "$W/prepare" && printf '%s' "$CONTENT" > "$W/prepare/Dockerfile"`,
		"W="+work, "CONTENT="+df); err != nil {
		return "", nil, fmt.Errorf("write the plan's Dockerfile: %w", err)
	}
	fmt.Fprintf(log, "Fetching the source and looking for %s\n", dockerfileName(job))
	for try := 1; ; try++ {
		code, err := r.buildctl(ctx, daemon, prepareCommand(job, work, local, vars, withToken), env, io.Discard, log)
		log.flush()
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		if err != nil {
			return "", nil, cutOffError{fmt.Errorf("run buildctl: %w", err)}
		}
		if code == 0 {
			break
		}
		if code > 128 {
			return "", nil, cutOffError{failure(log, code)}
		}
		err, passing := planFailure(failure(log, code))
		if !passing || try == planTries {
			return "", nil, err
		}
		fmt.Fprintf(log, "\nRailpack could not fetch what it needs. Trying again.\n")
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-time.After(time.Duration(try) * r.RetryWait):
		}
	}
	method, err := r.readFile(ctx, daemon, work+"/out/plan/method")
	if err != nil {
		return "", nil, fmt.Errorf("read the plan: %w", err)
	}
	switch method = strings.TrimSpace(method); method {
	case BuilderDockerfile:
		return method, nil, nil
	case BuilderRailpack:
	default:
		return "", nil, fmt.Errorf("the plan names no builder: %q", method)
	}
	if job.GetBuilder() == "" {
		fmt.Fprintf(log, "\nNo %s here: building with Railpack %s.\n", dockerfileName(job), RailpackVersion)
	}
	plan, err := r.readFile(ctx, daemon, work+"/out/plan/railpack-plan.json")
	if err != nil {
		return "", nil, fmt.Errorf("read the Railpack plan: %w", err)
	}
	out, added, err := withPort([]byte(plan), defaultPort)
	if err != nil {
		return "", nil, fmt.Errorf("read the Railpack plan: %w", err)
	}
	if added {
		if err := r.shell(ctx, daemon, `printf '%s' "$CONTENT" > "$F"`,
			"F="+work+"/out/plan/railpack-plan.json", "CONTENT="+string(out)); err != nil {
			return "", nil, fmt.Errorf("write the Railpack plan: %w", err)
		}
	}
	return method, r.foundSite(ctx, daemon, work), nil
}

// foundSite reads which website Railpack says a build comes to, or nil if it
// comes to an app that runs. The build goes on either way.
func (r *Runner) foundSite(ctx context.Context, daemon, work string) *agentv1.FoundSite {
	raw, err := r.readFile(ctx, daemon, work+"/out/plan/railpack-info.json")
	if err != nil {
		return nil // it has rules of its own for serving it
	}
	var info struct {
		Metadata map[string]string `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		r.Log.Warn("read what Railpack says about the build", "err", err)
		return nil
	}
	dir := info.Metadata["staticOutputDir"]
	if !path.IsAbs(dir) || path.Clean(dir) == "/" {
		return nil
	}
	return &agentv1.FoundSite{Folder: path.Clean(dir), Framework: info.Metadata["staticFramework"],
		Assets: strings.Trim(info.Metadata["staticAssetsDir"], "/"), Index: info.Metadata["staticIndexFallback"] == "true"}
}

// withPort gives the image a PORT variable when the plan sets none, so apps
// that listen on $PORT are reachable at the port domains route to. Anything
// else in the plan is kept as it is.
func withPort(plan []byte, port int) ([]byte, bool, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(plan, &doc); err != nil {
		return nil, false, err
	}
	var deploy map[string]json.RawMessage
	if raw, ok := doc["deploy"]; ok {
		if err := json.Unmarshal(raw, &deploy); err != nil {
			return nil, false, err
		}
	}
	if deploy == nil {
		deploy = map[string]json.RawMessage{}
	}
	vars := map[string]string{}
	if raw, ok := deploy["variables"]; ok && !bytes.Equal(raw, []byte("null")) {
		if err := json.Unmarshal(raw, &vars); err != nil {
			return nil, false, err
		}
	}
	if _, ok := vars["PORT"]; ok {
		return plan, false, nil
	}
	vars["PORT"] = strconv.Itoa(port)
	var err error
	if deploy["variables"], err = json.Marshal(vars); err != nil {
		return nil, false, err
	}
	if doc["deploy"], err = json.Marshal(deploy); err != nil {
		return nil, false, err
	}
	out, err := json.Marshal(doc)
	return out, true, err
}

// cleanWork removes a build's source and plan.
func (r *Runner) cleanWork(ctx context.Context, daemon, work string) {
	if err := r.shell(context.WithoutCancel(ctx), daemon, `rm -rf "$W"`, "W="+work); err != nil {
		r.Log.Warn("remove the build's work directory", "dir", work, "err", err)
	}
}

// shell runs a script in the BuildKit container; values go in as
// environment variables, never into the script.
func (r *Runner) shell(ctx context.Context, daemon, script string, env ...string) error {
	var out bytes.Buffer
	code, err := r.Docker.Exec(ctx, daemon, []string{"sh", "-c", script}, env, &out, &out)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("exit code %d: %s", code, strings.TrimSpace(out.String()))
	}
	return nil
}

// readFile reads a small file in the BuildKit container.
func (r *Runner) readFile(ctx context.Context, daemon, path string) (string, error) {
	var out, errOut bytes.Buffer
	code, err := r.Docker.Exec(ctx, daemon, []string{"cat", path}, nil, &out, &errOut)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", errors.New(strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

func (r *Runner) arch() string {
	if r.Arch != "" {
		return r.Arch
	}
	return runtime.GOARCH
}

// builderFor is the builder a job uses. A Dockerfile path other than the
// default means that Dockerfile, as the control plane also decides.
func builderFor(job *agentv1.Build) string {
	if job.GetBuilder() == "" && dockerfileName(job) != "Dockerfile" {
		return BuilderDockerfile
	}
	return job.GetBuilder()
}

func dockerfileName(job *agentv1.Build) string {
	if job.GetDockerfile() == "" {
		return "Dockerfile"
	}
	return job.GetDockerfile()
}

func withSecret(cmd []string, job *agentv1.Build, withToken bool) []string {
	if !withToken {
		return cmd
	}
	host := repoHost(job)
	kind := "GIT_AUTH_TOKEN"
	if host == bitbucketHost {
		kind = "GIT_AUTH_HEADER" // see tokenSecret
	}
	// Scoped to the repository's host, so no other git source in the build
	// sees it.
	return append(cmd, "--secret", "id="+kind+"."+host+",env="+tokenEnv)
}

// bitbucketHost is Bitbucket Cloud, whose access tokens work over HTTPS only
// as the user x-token-auth.
const bitbucketHost = "bitbucket.org"

func repoHost(job *agentv1.Build) string {
	host := job.GetRepository()
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	return strings.ToLower(host)
}

// tokenSecret is the build secret for a repository token. BuildKit sends a
// GIT_AUTH_TOKEN as the password of the user x-access-token, which GitHub,
// GitLab, Gitea and Forgejo accept; Bitbucket needs x-token-auth, so it gets
// a whole Authorization header instead.
func tokenSecret(job *agentv1.Build, token string) string {
	if repoHost(job) == bitbucketHost {
		return "basic " + base64.StdEncoding.EncodeToString([]byte("x-token-auth:"+token))
	}
	return token
}
