package build

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
)

// Builders a build can use. See docs/adr/0018-zero-config-builds.md.
const (
	BuilderDockerfile = "dockerfile"
	BuilderRailpack   = "railpack"
)

// Railpack, pinned: the CLI that writes the build plan and the BuildKit
// frontend that builds it come from the same release.
const (
	RailpackVersion  = "0.46.1"
	RailpackFrontend = "ghcr.io/railwayapp/railpack-frontend:v" + RailpackVersion
	// prepareBase is the image railpack prepare runs in.
	prepareBase = "alpine:3.22"
	// workRoot holds each build's source and plan, inside the BuildKit
	// container.
	workRoot = "/tmp/slipway-builds"
	// defaultPort is the PORT a Railpack image listens on unless the
	// service sets its own: the port a domain routes to by default.
	defaultPort = 80
)

// railpackReleases are the Linux builds of the Railpack CLI, by GOARCH, with
// the SHA-256 the release publishes.
var railpackReleases = map[string]struct{ target, sha256 string }{
	"amd64": {"x86_64-unknown-linux-musl", "3430e5a918f53b8a55aa3a9ee7f8265c1438947ecc587bc7491397cf1d372a60"},
	"arm64": {"arm64-unknown-linux-musl", "caec7d54b001862d87df480fe6b1d27991bc91910c16dfbc4cb4e65179d355ba"},
}

// prepareDockerfile fetches the source, then, unless it has the Dockerfile
// and may use it, has Railpack write a build plan for it. Its output is
// /src, the source, and /plan, with "method" saying which builder to use
// and, for Railpack, railpack-plan.json. BuildKit caches every step, so the
// CLI is downloaded once and a commit is planned once. The build variables
// named reach the plan step as secrets, which Railpack reads from its
// environment: the plan names them without their values.
func prepareDockerfile(arch string, names []string) (string, error) {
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
	return `FROM ` + prepareBase + ` AS railpack
ADD --checksum=sha256:` + rel.sha256 + ` ` + url + ` /tmp/railpack.tar.gz
RUN mkdir /tmp/railpack && tar -xzf /tmp/railpack.tar.gz -C /tmp/railpack \
 && install -m 0755 "$(find /tmp/railpack -type f -name railpack | head -n 1)" /usr/local/bin/railpack \
 && rm -rf /tmp/railpack /tmp/railpack.tar.gz

FROM railpack AS plan
ARG SLIPWAY_BUILDER
ARG SLIPWAY_DOCKERFILE
ARG SLIPWAY_VARIABLES
COPY --from=src . /app
RUN ` + mounts.String() + `mkdir /out \
 && if [ "$SLIPWAY_BUILDER" != ` + BuilderRailpack + ` ] && [ -f "/app/$SLIPWAY_DOCKERFILE" ]; then echo ` + BuilderDockerfile + ` > /out/method; \
    else railpack prepare /app ` + flags.String() + `--plan-out /out/railpack-plan.json --error-missing-start && echo ` + BuilderRailpack + ` > /out/method; fi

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
		"--opt", "build-arg:SLIPWAY_BUILDER="+job.GetBuilder(),
		"--opt", "build-arg:SLIPWAY_DOCKERFILE="+dockerfileName(job),
		"--output", "type=local,dest="+work+"/out",
	)
	if vars.key != "" {
		cmd = append(cmd, "--opt", "build-arg:SLIPWAY_VARIABLES="+vars.key)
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
func (r *Runner) prepare(ctx context.Context, daemon string, job *agentv1.Build, work string, vars buildVars, env []string, withToken bool, log *logTail) (string, error) {
	return r.plan(ctx, daemon, job, work, "", vars, env, withToken, log)
}

// prepareLocal is prepare for source already in the BuildKit container.
func (r *Runner) prepareLocal(ctx context.Context, daemon string, job *agentv1.Build, work, local string, vars buildVars, log *logTail) (string, error) {
	return r.plan(ctx, daemon, job, work, local, vars, vars.env(), false, log)
}

func (r *Runner) plan(ctx context.Context, daemon string, job *agentv1.Build, work, local string, vars buildVars, env []string, withToken bool, log *logTail) (string, error) {
	var names []string
	for _, v := range vars.all {
		names = append(names, v.GetName())
	}
	df, err := prepareDockerfile(r.arch(), names)
	if err != nil {
		return "", err
	}
	if err := r.shell(ctx, daemon, `rm -rf "$W" && mkdir -p "$W/prepare" && printf '%s' "$CONTENT" > "$W/prepare/Dockerfile"`,
		"W="+work, "CONTENT="+df); err != nil {
		return "", fmt.Errorf("write the plan's Dockerfile: %w", err)
	}
	fmt.Fprintf(log, "Fetching the source and looking for %s\n", dockerfileName(job))
	code, err := r.Docker.Exec(ctx, daemon, prepareCommand(job, work, local, vars, withToken), env, io.Discard, log)
	log.flush()
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "", fmt.Errorf("run buildctl: %w", err)
	case code != 0:
		err := failure(log, code)
		if strings.Contains(err.Error(), "railpack prepare") {
			return "", errors.New("Railpack found no way to build this repository: see the build log, or add a Dockerfile")
		}
		return "", err
	}
	method, err := r.readFile(ctx, daemon, work+"/out/plan/method")
	if err != nil {
		return "", fmt.Errorf("read the plan: %w", err)
	}
	switch method = strings.TrimSpace(method); method {
	case BuilderDockerfile:
		return method, nil
	case BuilderRailpack:
	default:
		return "", fmt.Errorf("the plan names no builder: %q", method)
	}
	if job.GetBuilder() == "" {
		fmt.Fprintf(log, "\nNo %s here: building with Railpack %s.\n", dockerfileName(job), RailpackVersion)
	}
	plan, err := r.readFile(ctx, daemon, work+"/out/plan/railpack-plan.json")
	if err != nil {
		return "", fmt.Errorf("read the Railpack plan: %w", err)
	}
	out, added, err := withPort([]byte(plan), defaultPort)
	if err != nil {
		return "", fmt.Errorf("read the Railpack plan: %w", err)
	}
	if added {
		if err := r.shell(ctx, daemon, `printf '%s' "$CONTENT" > "$F"`,
			"F="+work+"/out/plan/railpack-plan.json", "CONTENT="+string(out)); err != nil {
			return "", fmt.Errorf("write the Railpack plan: %w", err)
		}
	}
	return method, nil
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
