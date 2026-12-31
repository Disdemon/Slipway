package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Disdemon/Slipway/internal/cron"
	"github.com/Disdemon/Slipway/internal/workload"
)

// stringList is a flag that can be given more than once.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func runService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip run --name NAME --image IMAGE [flags] [-- command args...]
       slip run --name NAME --git URL [--branch B] [flags] [-- command args...]

Creates a service, or replaces it if NAME already exists in the project.
Slipway picks a server for it unless --node pins it to one. Each --domain
serves the service over HTTPS through the server's edge proxy; point the
domain's DNS at that server. The flags describe the whole service: leaving
out --node or --domain removes an earlier pin or domains.

Every change to the container is a deploy. The new version takes traffic only
once it passes its health check; if it fails, the previous version keeps
serving and the service rolls back to it. slip run waits for the outcome
unless given --detach. Running the same spec again retries a failed deploy.

With --git instead of --image, Slipway builds the service from the repository
on a server marked as a builder (slip nodes builder), and deploys each build.
It builds the repository's Dockerfile, or, when it has none, detects the
language and builds it with Railpack (--builder picks one). It builds the head of the branch when the service is new or
its source changes; slip deploy builds again, and slip webhook sets up builds
on every push. A private repository needs a token: --git-token-stdin.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	node := fs.String("node", "", "pin the service to this server; leave out to let Slipway choose")
	name := fs.String("name", "", "service name: lowercase letters, digits and dashes")
	image := fs.String("image", "", "image reference, such as nginx:1.27")
	gitRepo := fs.String("git", "", "build from this repository's https URL instead of running an image")
	branch := fs.String("branch", "", "branch to build, with --git (default main)")
	dockerfile := fs.String("dockerfile", "", "path of the Dockerfile in the build context, with --git (default Dockerfile)")
	buildContext := fs.String("context", "", "directory of the repository to build in, with --git (default the root)")
	builder := fs.String("builder", "", "how to build, with --git: auto (the Dockerfile if there is one, else Railpack), dockerfile or railpack (default auto)")
	var watch stringList
	fs.Var(&watch, "watch", "with --git, build on a push only when it changes this path of the repository, a glob such as api/**; !GLOB ignores one (repeatable)")
	waitForCI := fs.Bool("wait-for-ci", false, "with --git, deploy a pushed commit only once every check the git host reports on it succeeded (turn it off with slip wait-for-ci NAME off)")
	ciTimeout := fs.Duration("ci-timeout", 0, "with --wait-for-ci, how long to wait before giving up on a commit, 1m to 24h (default 1h)")
	ciMinWait := fs.Duration("ci-min-wait", 0, "with --wait-for-ci, the least to wait after a push for checks to report, 30s to 1h (default 2m)")
	tokenStdin := fs.Bool("git-token-stdin", false, "read a token for the repository from standard input: for private repositories and commit statuses")
	var ports, env, volumes, domains, buildVars, buildOnlyVars stringList
	fs.Var(&buildVars, "build-var", "give the builds a variable as well as the container: NAME of one set with -e, or NAME=VALUE, with --git (repeatable)")
	fs.Var(&buildOnlyVars, "build-only-var", "as --build-var, but the container does not get it (repeatable)")
	fs.Var(&domains, "domain", "serve the service at a domain over HTTPS, HOST or HOST:CONTAINER_PORT; the port defaults to 80 (repeatable)")
	fs.Var(&ports, "p", "publish a port, HOST:CONTAINER[/udp] or IP:HOST:CONTAINER (repeatable)")
	fs.Var(&env, "e", "set an environment variable, KEY=VALUE; a value can refer to another service's variable as ${{service.KEY}} (repeatable)")
	fs.Var(&volumes, "v", "mount a named volume, NAME:/path[:ro] (repeatable)")
	var files stringList
	fs.Var(&files, "file", "write a text file of this computer into the container before it starts, LOCAL:/path (repeatable)")
	memory := fs.String("memory", "", "memory limit, such as 256m or 1g")
	cpus := fs.Float64("cpus", 0, "CPU limit in cores, such as 0.5")
	reserveMemory := fs.String("reserve-memory", "", "memory its server keeps for it when others want it too, such as 256m")
	reserveCPUs := fs.Float64("reserve-cpus", 0, "CPU its server keeps for it when others want it too, in cores, such as 0.5")
	entrypoint := fs.String("entrypoint", "", "a program to run instead of the image's entrypoint, with the command as its arguments")
	user := fs.String("user", "", "who the container runs as, USER[:GROUP], instead of the image's user")
	workDir := fs.String("workdir", "", "the folder the container's program starts in, instead of the image's")
	hostname := fs.String("hostname", "", "what the container calls itself")
	health := addHealthFlags(fs)
	preDeploy := fs.String("pre-deploy", "", "a command to run before each deploy, such as a database migration (see slip pre-deploy -h)")
	preDeployTime := fs.Duration("pre-deploy-timeout", 0, "how long it may run, up to 1h (default 10m)")
	once := fs.Bool("once", false, "run once per deploy and stop, as a service that fills a database does, instead of being kept running")
	onceRetries := fs.Int("once-retries", 0, "with --once, how many times to start it again after it failed, up to 20")
	onceTimeout := fs.Duration("once-timeout", 0, "with --once, how long it may take, up to 24h (default 1h)")
	var waitFor stringList
	fs.Var(&waitFor, "wait-for", "start a new version only once the latest deploy of this service of the environment ended well (repeatable)")
	site := fs.Bool("site", false, "serve it as a website of files only, without a container")
	siteFolder := fs.String("site-folder", "", "with --site, the folder of the app that holds the website, such as dist (default the one the build found)")
	siteFallback := fs.String("site-fallback", "", "with --site, what an address without a file gets: index for index.html, not_found for 404.html (default what the build found)")
	trace := fs.Bool("trace", false, "record what the app does for each request, for slip traces")
	traceLanguage := fs.String("trace-language", "", "with --trace, what the app is written in: node, python, java, dotnet, or own if it sends its traces itself (default what its image shows)")
	traceEvery := fs.Int("trace-every", 1, "with --trace, record one request in 1, 4, 16, 64 or 256")
	stopFirst := fs.Bool("stop-first", false, "stop the old version before the new one starts, for a program that must never run twice; it is down in between")
	detach := fs.Bool("detach", false, "return at once instead of waiting for the deploy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*once && (*onceRetries != 0 || *onceTimeout != 0) {
		return errors.New("--once-retries and --once-timeout go with --once")
	}
	if !*site && (*siteFolder != "" || *siteFallback != "") {
		return errors.New("--site-folder and --site-fallback go with --site")
	}
	if !*trace && (*traceLanguage != "" || *traceEvery != 1) {
		return errors.New("--trace-language and --trace-every go with --trace")
	}
	if *name == "" || (*image == "") == (*gitRepo == "") {
		fs.Usage()
		return errors.New("run needs --name, and either --image or --git")
	}
	if *gitRepo == "" && (*branch != "" || *dockerfile != "" || *buildContext != "" || *builder != "" || *tokenStdin ||
		*waitForCI || *ciTimeout != 0 || *ciMinWait != 0 || len(watch)+len(buildVars)+len(buildOnlyVars) > 0) {
		return errors.New("--branch, --dockerfile, --context, --builder, --watch, --wait-for-ci, --build-var, --build-only-var and --git-token-stdin go with --git")
	}
	if (*ciTimeout != 0 || *ciMinWait != 0) && !*waitForCI {
		return errors.New("--ci-timeout and --ci-min-wait go with --wait-for-ci")
	}

	spec := workload.Spec{Name: *name, Image: *image, Command: fs.Args(), CPUMillis: int64(*cpus * 1000), CPUReserved: int64(*reserveCPUs * 1000),
		Entrypoint: cron.Argv(*entrypoint), User: *user, WaitFor: waitFor, StopFirst: *stopFirst}
	if *workDir != "" || *hostname != "" {
		spec.Container = &workload.Container{WorkDir: *workDir, Hostname: *hostname}
	}
	if *site {
		spec.Site = &workload.Site{Folder: *siteFolder, Fallback: *siteFallback}
	}
	if *trace {
		spec.Trace = &workload.Trace{Language: *traceLanguage, Every: *traceEvery}
	}
	if *once {
		spec.Once = &workload.Once{Retries: *onceRetries, TimeoutSeconds: int(onceTimeout.Seconds())}
	}
	for _, p := range ports {
		port, err := parsePort(p)
		if err != nil {
			return err
		}
		spec.Ports = append(spec.Ports, port)
	}
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			return fmt.Errorf("-e %q: want KEY=VALUE", e)
		}
		if spec.Env == nil {
			spec.Env = map[string]string{}
		}
		spec.Env[k] = v
	}
	var scopes map[string]string
	for _, l := range []struct {
		flag  stringList
		scope string
	}{{buildVars, "build"}, {buildOnlyVars, "build-only"}} {
		for _, v := range l.flag {
			k, value, set := strings.Cut(v, "=")
			if k == "" {
				return fmt.Errorf("--%s-var %q: want NAME or NAME=VALUE", l.scope, v)
			}
			if set {
				if spec.Env == nil {
					spec.Env = map[string]string{}
				}
				spec.Env[k] = value
			}
			if scopes == nil {
				scopes = map[string]string{}
			}
			scopes[k] = l.scope
		}
	}
	for _, v := range volumes {
		vol, err := parseVolume(v)
		if err != nil {
			return err
		}
		spec.Volumes = append(spec.Volumes, vol)
	}
	for _, f := range files {
		if err := addFile(&spec, f); err != nil {
			return err
		}
	}
	if *memory != "" {
		n, err := parseBytes(*memory)
		if err != nil {
			return err
		}
		spec.MemoryBytes = n
	}
	if *reserveMemory != "" {
		n, err := parseBytes(*reserveMemory)
		if err != nil {
			return fmt.Errorf("--reserve%s", strings.TrimPrefix(err.Error(), "-"))
		}
		spec.MemoryReserved = n
	}
	hc, err := health.check()
	if err != nil {
		return err
	}
	spec.Health = hc
	seconds, err := preDeployTimeout(*preDeployTime)
	if err != nil {
		return err
	}
	switch command := strings.TrimSpace(*preDeploy); {
	case command != "":
		spec.PreDeploy = &workload.PreDeploy{Command: command, TimeoutSeconds: seconds}
	case seconds != 0:
		return errors.New("--pre-deploy-timeout goes with --pre-deploy")
	}
	check := spec
	if *gitRepo != "" {
		check.Image = "slipway.local/check:b1" // the image will be the build's
	}
	if err := check.Validate(); err != nil {
		return err
	}

	body := struct {
		workload.Spec
		PinnedNode string     `json:"pinned_node,omitempty"`
		Domains    []domain   `json:"domains,omitempty"`
		Git        *gitSource `json:"git,omitempty"`
		GitToken   *string    `json:"git_token,omitempty"`
		// BuildVars, left out, keeps the service's.
		BuildVars map[string]string `json:"build_vars,omitempty"`
	}{Spec: spec, PinnedNode: *node, BuildVars: scopes}
	if *gitRepo != "" {
		body.Git = &gitSource{Repository: *gitRepo, Branch: *branch, Dockerfile: *dockerfile, Context: *buildContext, Builder: *builder, Watch: watch}
		if *waitForCI {
			body.Git.WaitForCI, body.Git.CITimeoutSeconds = waitForCI, int(*ciTimeout/time.Second)
			body.Git.CIMinWaitSeconds = int(*ciMinWait / time.Second)
		}
		if *tokenStdin {
			token, err := readToken()
			if err != nil {
				return err
			}
			body.GitToken = &token
		}
	}
	for _, d := range domains {
		dom, err := parseDomain(d)
		if err != nil {
			return err
		}
		body.Domains = append(body.Domains, dom)
	}
	var svc serviceView
	if err := c.do(http.MethodPut, scope.ref(spec.Name).path(""), body, &svc); err != nil {
		return err
	}
	for _, d := range svc.Domains {
		if svc.NodeID != "" {
			fmt.Fprintf(stdout, "  https://%s -> port %d (point its DNS at %s)\n", d.Host, d.Port, svc.NodeID)
		}
	}
	if svc.Deploy.Status == "pending" && svc.Deploy.Number > 1 && !spec.StopFirst && spec.StopsFirst() {
		fmt.Fprintln(stdout, "Note: it publishes host ports or mounts volumes, so the old container stops before the new one starts.")
	}
	printNotes(stdout, svc.Notes)
	if svc.Git != nil {
		return reportBuild(c, svc, !*detach, waitTimeout(spec)+defaultBuildWait, stdout)
	}
	return reportDeploy(c, svc, !*detach, waitTimeout(spec), stdout)
}

// printNotes prints what the server says a change did not do.
func printNotes(w io.Writer, notes []string) {
	for _, n := range notes {
		fmt.Fprintf(w, "Note: %s\n", n)
	}
}

// domain is a service domain as the API takes and returns it.
type domain struct {
	Host string `json:"host"`
	Port int    `json:"port,omitempty"`
}

// parseDomain parses HOST or HOST:PORT. The server validates the host.
func parseDomain(s string) (domain, error) {
	host, port, found := strings.Cut(s, ":")
	d := domain{Host: strings.ToLower(strings.TrimSpace(host))}
	if d.Host == "" || strings.Contains(s, "/") {
		return d, fmt.Errorf("--domain %q: want HOST or HOST:CONTAINER_PORT, such as app.example.com:8080", s)
	}
	if found {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return d, fmt.Errorf("--domain %q: %q is not a port", s, port)
		}
		d.Port = n
	}
	return d, nil
}

func formatDomains(ds []domain) string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.Host
		if d.Port != 80 {
			out[i] += "->" + strconv.Itoa(d.Port)
		}
	}
	return strings.Join(out, ", ")
}

// statusView is what the service's server reported about it.
type statusView struct {
	State       string `json:"state"`
	ContainerID string `json:"container_id"`
	Message     string `json:"message"`
	Current     bool   `json:"current"`
	Trouble     *struct {
		Text    string    `json:"text"`
		At      time.Time `json:"at"`
		Ongoing bool      `json:"ongoing"`
	} `json:"trouble"`
}

// serviceView is a service as the API returns it.
type serviceView struct {
	Project     string        `json:"project"`
	Environment string        `json:"environment"`
	Name        string        `json:"name"`
	SecretKeys  []string      `json:"secret_keys"`
	Spec        workload.Spec `json:"spec"`
	PinnedNode  string        `json:"pinned_node"`
	NodeID      string        `json:"node_id"`
	Domains     []domain      `json:"domains"`
	// Maintenance is set once maintenance mode was used.
	Maintenance *maintenanceView `json:"maintenance"`
	Deploy      deploySummary    `json:"deploy"`
	Git         *gitSource       `json:"git"`
	GitTokenSet bool             `json:"git_token_set"`
	Build       buildSummary     `json:"build"`
	// BuildVars names what the builds get: "build" or "build-only".
	BuildVars map[string]string `json:"build_vars"`
	// Notes say what a change did not do.
	Notes         []string        `json:"notes"`
	Status        *statusView     `json:"status"`
	Replicas      int             `json:"replicas"`
	ReplicaStatus []replicaStatus `json:"replica_status"`
	Autoscale     *autoscale      `json:"autoscale"`
	// Moves are its newest move to another server, and older ones that left
	// something there.
	Moves []moveView `json:"moves"`
	// Upgrades are a database's newest move to a newer version, and older
	// ones that left data behind.
	Upgrades []upgradeView `json:"upgrades"`
	// Failover is a database's second copy on another server.
	Failover       *failoverView   `json:"failover"`
	FailoverStatus *failoverStatus `json:"failover_status"`
}

func (s serviceView) ref() svcRef {
	return svcRef{project: s.Project, env: s.Environment, name: s.Name}
}

// svcRef names a service: its project, its environment ("" or production
// for production) and its name.
type svcRef struct{ project, env, name string }

func (r svcRef) production() bool { return r.env == "" || r.env == defaultEnvironment }

// path is the service's API path, followed by suffix.
func (r svcRef) path(suffix string) string {
	p := "/api/v1/projects/" + url.PathEscape(r.project) + "/services/" + url.PathEscape(r.name) + suffix
	if !r.production() {
		p += "?environment=" + url.QueryEscape(r.env)
	}
	return p
}

// String is project/name in production, project/environment/name elsewhere.
func (r svcRef) String() string {
	if r.production() {
		return r.project + "/" + r.name
	}
	return r.project + "/" + r.env + "/" + r.name
}

// flags are the flags that name the service's project and environment, for
// hints: " --project shop --environment staging".
func (r svcRef) flags() string {
	f := " --project " + r.project
	if !r.production() {
		f += " --environment " + r.env
	}
	return f
}

const defaultEnvironment = "production"

// scopeFlags are the --project and --environment flags of commands that act
// on one service.
type scopeFlags struct{ project, env *string }

func addScopeFlags(fs *flag.FlagSet) scopeFlags {
	return scopeFlags{
		project: fs.String("project", "default", "project the service belongs to"),
		env:     fs.String("environment", "", "environment of the project the service is in (default production)"),
	}
}

func (s scopeFlags) ref(name string) svcRef {
	return svcRef{project: *s.project, env: *s.env, name: name}
}

func listServices(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ps", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "", "only list this project's services")
	env := fs.String("environment", "", "only list this environment's services, with --project")
	watch := fs.Bool("watch", false, "keep the list on screen, updating it as services change")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := "/api/v1/services"
	if *project != "" {
		path = projectPath(*project) + "/services"
		if *env != "" {
			path += "?environment=" + url.QueryEscape(*env)
		}
	} else if *env != "" {
		return errors.New("--environment goes with --project")
	}
	if *watch {
		return watchServices(c, path, stdout)
	}
	return printServices(c, path, stdout)
}

// printServices prints the services at path as a table.
func printServices(c *client, path string, stdout io.Writer) error {
	var resp struct {
		Services []serviceView `json:"services"`
	}
	if err := c.do(http.MethodGet, path, nil, &resp); err != nil {
		return err
	}
	if len(resp.Services) == 0 {
		fmt.Fprintln(stdout, "No services yet. Start one with: slip run --name web --image nginx:1.27 -p 8080:80")
		return nil
	}

	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PROJECT\tENVIRONMENT\tNAME\tIMAGE\tDOMAINS\tPORTS\tSERVER\tSTATE\tCONTAINER\tMESSAGE")
	unplaced := 0
	for _, s := range resp.Services {
		state, container, msg := serviceState(s)
		if s.Maintenance != nil && s.Maintenance.Enabled {
			state += ", in maintenance"
		}
		if s.NodeID == "" {
			unplaced++
		}
		server := s.NodeID
		if server == "" {
			server = "-"
		}
		if s.PinnedNode != "" {
			server += " (pinned)"
		}
		if len(s.ReplicaStatus) > 1 {
			server, state = replicaSummary(s)
		}
		image := s.Spec.Image
		if s.Git != nil {
			image = shortRepo(s.Git.Repository) + "@" + s.Git.Branch
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Project, orDash(s.Environment), s.Name, image,
			formatDomains(s.Domains), formatPorts(s.Spec.Ports), server, state, container, msg)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if unplaced > 0 {
		fmt.Fprintf(stdout, "\n%d service(s) are waiting for a server. A service with volumes whose server was\n"+
			"removed waits until you pin it to another one: slip run ... --node <node-id>\n", unplaced)
	}
	return nil
}

// serviceState sums up a service for slip ps.
func serviceState(s serviceView) (state, container, msg string) {
	state, container, msg = workloadState(s)
	if s.Git == nil {
		return state, container, msg
	}
	b := s.Build
	switch {
	case b.Status == "waiting" && s.Spec.Image == "":
		return "waiting for CI", "", b.Message
	case b.Status == "waiting":
		return state + ", waiting for CI", container, msg
	case s.Spec.Image == "" && b.Status == "ci_failed":
		return "CI failed", "", b.Message
	case b.Status == "ci_failed" && msg == "":
		msg = b.Message
	case b.active() && s.Spec.Image == "":
		return fmt.Sprintf("building #%d", b.Number), "", ""
	case b.active():
		return fmt.Sprintf("%s, building #%d", state, b.Number), container, msg
	case s.Spec.Image == "" && b.Status == "failed":
		return fmt.Sprintf("build #%d failed", b.Number), "", b.Message
	case s.Spec.Image == "":
		return "no image", "", "build it with slip deploy"
	case b.Status == "failed" && msg == "":
		msg = fmt.Sprintf("build #%d failed: %s", b.Number, b.Message)
	}
	return state, container, msg
}

func workloadState(s serviceView) (state, container, msg string) {
	switch {
	case s.NodeID == "":
		return "unplaced", "", ""
	case s.Status == nil:
		return "pending", "", ""
	}
	state = s.Status.State
	if !s.Status.Current && state != "failed" {
		state = "updating"
		if s.Deploy.Status == "pending" {
			state = fmt.Sprintf("deploying #%d", s.Deploy.Number)
		}
	}
	msg = s.Status.Message
	if t := s.Status.Trouble; t != nil {
		msg = t.Text
		if !t.Ongoing {
			msg += " (" + t.At.Local().Format("Jan 2 15:04") + ")"
		}
	}
	return state, shortID(s.Status.ContainerID), msg
}

func duplicateService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("duplicate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip duplicate [--project P] [--environment E] [--detach] NAME NEW-NAME

Makes a new service in the same environment with the settings, variables and
secrets of another. It gets none of its data: volumes start empty, and a
database is a new one with its own passwords. Domains, ports open on the
server and cron jobs stay with the first one.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	detach := fs.Bool("detach", false, "return at once instead of waiting for the deploy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return errors.New("duplicate needs a service and a name for the new one")
	}
	var svc serviceView
	if err := c.do(http.MethodPost, scope.ref(fs.Arg(0)).path("/duplicate"), map[string]string{"name": fs.Arg(1)}, &svc); err != nil {
		return err
	}
	printNotes(stdout, svc.Notes)
	return reportBuild(c, svc, !*detach, waitTimeout(svc.Spec)+defaultBuildWait, stdout)
}

func removeService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("rm needs exactly one service name")
	}
	ref := scope.ref(fs.Arg(0))
	if err := c.do(http.MethodDelete, ref.path(""), nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s removed. Its volumes are kept on its server.\n", ref)
	return nil
}

func projectsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 0:
		var resp struct {
			Projects []projectView `json:"projects"`
		}
		if err := c.do(http.MethodGet, "/api/v1/projects", nil, &resp); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tENVIRONMENTS\tCREATED")
		for _, p := range resp.Projects {
			var names []string
			for _, e := range p.Environments {
				names = append(names, e.Name)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Name, orDash(strings.Join(names, ", ")), p.CreatedAt.Local().Format(time.DateTime))
		}
		return tw.Flush()
	case len(args) == 2 && args[0] == "create":
		if err := c.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": args[1]}, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Project %s created. Add a service with: slip run --project %s --name web --image nginx:1.27\n", args[1], args[1])
		return nil
	case len(args) >= 2 && args[0] == "rm":
		fs := flag.NewFlagSet("projects rm", flag.ContinueOnError)
		fs.SetOutput(stderr)
		services := fs.Int("services", 0, "how many services to delete with it: all it has, or nothing goes")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New("usage: slip projects rm [--services N] <name>")
		}
		var body any
		if *services != 0 {
			body = map[string]int{"services": *services}
		}
		if err := c.do(http.MethodDelete, "/api/v1/projects/"+url.PathEscape(fs.Arg(0)), body, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Project %s removed.\n", fs.Arg(0))
		return nil
	default:
		return errors.New("usage: slip projects | slip projects create <name> | slip projects rm [--services N] <name>")
	}
}

// parsePort parses HOST:CONTAINER[/udp] or IP:HOST:CONTAINER[/udp].
func parsePort(s string) (workload.Port, error) {
	bad := fmt.Errorf("-p %q: want HOST:CONTAINER[/udp] or IP:HOST:CONTAINER[/udp]", s)
	spec, proto, _ := strings.Cut(s, "/")
	var p workload.Port
	if proto != "" {
		p.Protocol = proto
	}
	i := strings.LastIndex(spec, ":")
	if i < 0 {
		return p, bad
	}
	hostPart, containerPart := spec[:i], spec[i+1:]
	if j := strings.LastIndex(hostPart, ":"); j >= 0 {
		p.HostIP = strings.Trim(hostPart[:j], "[]")
		hostPart = hostPart[j+1:]
	}
	var err error
	if p.HostPort, err = strconv.Atoi(hostPart); err != nil {
		return p, bad
	}
	if p.ContainerPort, err = strconv.Atoi(containerPart); err != nil {
		return p, bad
	}
	return p, nil
}

// parseVolume parses NAME:/path[:ro].
func parseVolume(s string) (workload.Volume, error) {
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 || (len(parts) == 3 && parts[2] != "ro") {
		return workload.Volume{}, fmt.Errorf("-v %q: want NAME:/path or NAME:/path:ro", s)
	}
	return workload.Volume{Name: parts[0], Path: parts[1], ReadOnly: len(parts) == 3}, nil
}

// parseBytes parses sizes such as 512m, 1g or 1048576.
func parseBytes(s string) (int64, error) {
	units := map[string]int64{"k": 1 << 10, "m": 1 << 20, "g": 1 << 30}
	mult := int64(1)
	lower := strings.TrimSuffix(strings.ToLower(s), "b")
	if lower == "" {
		return 0, fmt.Errorf("--memory %q: want a size such as 256m or 1g", s)
	}
	if u, ok := units[lower[len(lower)-1:]]; ok {
		mult = u
		lower = lower[:len(lower)-1]
	}
	n, err := strconv.ParseInt(lower, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("--memory %q: want a size such as 256m or 1g", s)
	}
	return n * mult, nil
}

func formatPorts(ports []workload.Port) string {
	var out []string
	for _, p := range ports {
		s := strconv.Itoa(p.HostPort) + "->" + strconv.Itoa(p.ContainerPort)
		if p.HostIP != "" {
			s = p.HostIP + ":" + s
		}
		if p.Protocol == "udp" {
			s += "/udp"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// addFile adds a file of this computer, given as LOCAL:/path, to a spec.
func addFile(spec *workload.Spec, arg string) error {
	// The local part may be a Windows path, with a colon of its own.
	i := strings.LastIndex(arg, ":/")
	if i <= 0 || arg[i+2:] == "" {
		return fmt.Errorf("--file %q: want LOCAL:/path, such as ./app.conf:/etc/app.conf", arg)
	}
	content, err := os.ReadFile(arg[:i])
	if err != nil {
		return err
	}
	if len(content) > workload.MaxFileBytes {
		return fmt.Errorf("--file %s: a file can hold at most %d KiB", arg[:i], workload.MaxFileBytes>>10)
	}
	if bytes.IndexByte(content, 0) >= 0 {
		return fmt.Errorf("--file %s: only text files can be added", arg[:i])
	}
	f := workload.File{Path: arg[i+1:], Variable: workload.FileVariable(arg[i+1:])}
	if _, taken := spec.Env[f.Variable]; taken {
		return fmt.Errorf("--file %s: %s is already used by another file or variable", arg, f.Variable)
	}
	if spec.Env == nil {
		spec.Env = map[string]string{}
	}
	spec.Env[f.Variable] = string(content)
	spec.Files = append(spec.Files, f)
	return nil
}
