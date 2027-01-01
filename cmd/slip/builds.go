package main

import (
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
)

// gitSource is a service's git source as the API returns it.
type gitSource struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch,omitempty"`
	Dockerfile string `json:"dockerfile,omitempty"`
	Context    string `json:"context,omitempty"`
	Builder    string `json:"builder,omitempty"`
	// Watch are the paths a push must change to build the service.
	Watch []string `json:"watch,omitempty"`
	// WaitForCI holds pushed commits until their CI passes, for at most
	// CITimeoutSeconds, an hour if zero.
	WaitForCI        *bool `json:"wait_for_ci,omitempty"`
	CITimeoutSeconds int   `json:"ci_timeout_seconds,omitempty"`
	CIMinWaitSeconds int   `json:"ci_min_wait_seconds,omitempty"`
	// TimeoutSeconds is how long a build may take, an hour if zero.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// buildSummary is a service's latest build.
type buildSummary struct {
	Number  int    `json:"number"`
	Status  string `json:"status"`
	Commit  string `json:"commit"`
	Message string `json:"message"`
	// CIURL links to the check that holds or failed the build.
	CIURL string `json:"ci_url"`
}

func (b buildSummary) active() bool {
	return b.Status == "waiting" || b.Status == "queued" || b.Status == "running"
}

// buildView is one build.
type buildView struct {
	buildSummary
	Source     gitSource  `json:"source"`
	Trigger    string     `json:"trigger"`
	Title      string     `json:"title"`
	Image      string     `json:"image"`
	Deploy     int        `json:"deploy"`
	Log        string     `json:"log"`
	LogSize    int64      `json:"log_size"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// stdin is where --git-token-stdin reads from.
var stdin io.Reader = os.Stdin

// defaultBuildWait is how long slip deploy waits for a build and its deploy.
const defaultBuildWait = 30 * time.Minute

func shortCommit(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}

// readToken reads a git token from stdin.
func readToken() (string, error) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 64<<10))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("--git-token-stdin: give one token on standard input, such as: echo $GITHUB_TOKEN | slip run ...")
	}
	return token, nil
}

// reportBuild prints what a run of a service built from git started, and
// follows it unless wait is false.
func reportBuild(c *client, svc serviceView, wait bool, timeout time.Duration, stdout io.Writer) error {
	b := svc.Build
	if !b.active() {
		if svc.Spec.Image == "" {
			fmt.Fprintf(stdout, "%s has no image yet. Build it with: slip deploy%s %s\n", svc.ref(), svc.ref().flags(), svc.Name)
			return nil
		}
		return reportDeploy(c, svc, wait, timeout, stdout)
	}
	fmt.Fprintf(stdout, "%s build #%d of %s (%s) queued on %s.\n", svc.ref(), b.Number, shortCommit(b.Commit),
		svc.Git.Branch, svc.NodeID)
	if !wait {
		fmt.Fprintf(stdout, "Follow it with: slip builds%s %s\n", svc.ref().flags(), svc.Name)
		return nil
	}
	return followBuild(c, svc.ref(), b.Number, timeout, stdout)
}

// followBuild prints a build's log as it arrives, then follows the deploy it
// makes. It returns an error if the build or the deploy failed.
func followBuild(c *client, svc svcRef, number int, timeout time.Duration, stdout io.Writer) error {
	ref := fmt.Sprintf("%s build #%d", svc, number)
	path := svc.path(fmt.Sprintf("/builds/%d", number))
	deadline := time.Now().Add(timeout)
	var printed int64
	said := ""
	for {
		var b buildView
		if err := c.poll(path, &b, deadline, stdout); err != nil {
			return err
		}
		if b.Status == "waiting" && said != "waiting" {
			fmt.Fprintln(stdout, "Waiting for CI"+suffix(b.Message))
			said = "waiting"
		}
		if b.Status == "queued" && said != "queued" {
			fmt.Fprintln(stdout, "Waiting for the builder...")
			said = "queued"
		}
		printed = printLog(stdout, b, printed)
		switch b.Status {
		case "succeeded":
			fmt.Fprintf(stdout, "%s succeeded.\n", ref)
			if b.Deploy == 0 {
				why, refused := strings.CutPrefix(b.Message, "not deployed: ")
				fmt.Fprintf(stdout, "It was not deployed: %s\n", orDash(why))
				if refused && !strings.HasSuffix(why, " is newer") {
					return errors.New("the build was not deployed")
				}
				return nil
			}
			return waitForDeploy(c, svc, b.Deploy, time.Until(deadline)+time.Minute, stdout)
		case "failed":
			fmt.Fprintf(stdout, "%s failed: %s\n", ref, orDash(b.Message))
			fmt.Fprintln(stdout, "Nothing was deployed; the service keeps running what it ran before.")
			return errors.New("build failed")
		case "canceled":
			fmt.Fprintf(stdout, "%s was canceled: %s\n", ref, orDash(strings.TrimPrefix(b.Message, "canceled ")))
			return nil
		case "ci_failed":
			fmt.Fprintf(stdout, "%s was not built: %s\n", ref, orDash(b.Message))
			if b.CIURL != "" {
				fmt.Fprintln(stdout, b.CIURL)
			}
			return errors.New("CI did not pass")
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stdout, "%s is still %s. Follow it with: slip builds%s --log %d %s\n", ref, b.Status, svc.flags(), number, svc.name)
			return errStillGoing
		}
		time.Sleep(pollInterval)
	}
}

// errStillGoing is a wait that ended before what it waited for.
var errStillGoing = errors.New("gave up waiting; it goes on without slip")

// printLog prints the part of a build's log after printed bytes, and returns
// how much of the log has been printed. The API keeps only the end of a log,
// so a gap is marked.
func printLog(w io.Writer, b buildView, printed int64) int64 {
	start := b.LogSize - int64(len(b.Log))
	if start < 0 {
		start = 0
	}
	if printed < start {
		fmt.Fprintf(w, "[... %d bytes of log not kept ...]\n", start-printed)
		printed = start
	}
	if from := printed - start; from < int64(len(b.Log)) {
		_, _ = io.WriteString(w, b.Log[from:])
	}
	return max(printed, b.LogSize)
}

func deployService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip deploy [--project P] [--environment E] [--commit SHA] NAME

Builds a service from git, at the head of its branch or at --commit, and
deploys the result. The deploy is health-checked; if it fails, the service
rolls back. slip deploy prints the build log as it runs, unless given
--detach.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	commit := fs.String("commit", "", "full commit SHA to build; by default the head of the service's branch")
	detach := fs.Bool("detach", false, "return at once instead of following the build")
	timeout := fs.Duration("wait", defaultBuildWait, "how long to wait for the build and its deploy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("deploy needs exactly one service name")
	}
	ref := scope.ref(fs.Arg(0))
	var body any
	if *commit != "" {
		body = map[string]string{"commit": *commit}
	}
	var b buildView
	if err := c.do(http.MethodPost, ref.path("/builds"), body, &b); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s build #%d of %s (%s) queued.\n", ref, b.Number, shortCommit(b.Commit), b.Source.Branch)
	if *detach {
		fmt.Fprintf(stdout, "Follow it with: slip builds%s %s\n", ref.flags(), ref.name)
		return nil
	}
	return followBuild(c, ref, b.Number, *timeout, stdout)
}

func listBuilds(c *client, args []string, stdout, stderr io.Writer) error {
	// A service can have one of these names too: alone, it is that.
	if len(args) > 1 {
		switch args[0] {
		case "cancel":
			return cancelBuild(c, args[1:], stdout, stderr)
		case "limit":
			return buildLimit(c, args[1:], stdout, stderr)
		}
	}
	fs := flag.NewFlagSet("builds", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	logOf := fs.Int("log", 0, "print the log of this build instead of the list")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("builds needs exactly one service name; to end a build: slip builds cancel NAME")
	}
	ref := scope.ref(fs.Arg(0))
	if *logOf != 0 {
		var b buildView
		if err := c.do(http.MethodGet, ref.path(fmt.Sprintf("/builds/%d", *logOf)), nil, &b); err != nil {
			return err
		}
		printLog(stdout, b, 0)
		if b.Status != "succeeded" && b.Status != "" {
			fmt.Fprintf(stdout, "\nBuild #%d is %s%s\n", b.Number, buildStatusWords(b.Status), suffix(b.Message))
			if b.CIURL != "" {
				fmt.Fprintln(stdout, b.CIURL)
			}
		}
		return nil
	}

	var resp struct {
		Builds []buildView `json:"builds"`
	}
	if err := c.do(http.MethodGet, ref.path("/builds"), nil, &resp); err != nil {
		return err
	}
	if len(resp.Builds) == 0 {
		fmt.Fprintf(stdout, "No builds yet. Start one with: slip deploy%s %s\n", ref.flags(), ref.name)
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "BUILD\tSTATUS\tCOMMIT\tTRIGGER\tCREATED\tTOOK\tNOTE")
	for _, b := range resp.Builds {
		took := "-"
		if b.FinishedAt != nil && b.StartedAt != nil {
			took = b.FinishedAt.Sub(*b.StartedAt).Round(time.Second).String()
		}
		fmt.Fprintf(tw, "#%d\t%s\t%s\t%s\t%s\t%s\t%s\n", b.Number, buildStatusWords(b.Status), shortCommit(b.Commit), b.Trigger,
			b.CreatedAt.Local().Format(time.DateTime), took, buildNote(b))
	}
	return tw.Flush()
}

// buildStatusWords names a build's status for people.
func buildStatusWords(s string) string {
	switch s {
	case "waiting":
		return "waiting for CI"
	case "ci_failed":
		return "CI failed"
	}
	return s
}

func suffix(msg string) string {
	if msg == "" {
		return "."
	}
	return ": " + msg
}

func buildNote(b buildView) string {
	var parts []string
	if b.Deploy != 0 {
		parts = append(parts, fmt.Sprintf("deploy #%d", b.Deploy))
	}
	if b.Message != "" {
		parts = append(parts, b.Message)
	} else if b.Title != "" {
		parts = append(parts, b.Title)
	}
	return strings.Join(parts, ": ")
}

func showWebhook(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("webhook", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("webhook needs exactly one service name")
	}
	ref := scope.ref(fs.Arg(0))
	project := scope.project
	var wh struct {
		URL         string `json:"url"`
		Path        string `json:"path"`
		Secret      string `json:"secret"`
		ContentType string `json:"content_type"`
		Repository  string `json:"repository"`
		Branch      string `json:"branch"`
		TokenSet    bool   `json:"token_set"`
		ViaApp      bool   `json:"via_app"`
		Provider    string `json:"provider"`
		Connection  string `json:"connection"`
		ViaConn     bool   `json:"via_connection"`
	}
	if err := c.do(http.MethodGet, ref.path("/webhook"), nil, &wh); err != nil {
		return err
	}
	repo := strings.TrimSuffix(wh.Repository, ".git")
	if wh.ViaApp {
		fmt.Fprintf(stdout, "The GitHub App is installed on %s's owner: its pushes and pull requests reach\n"+
			"Slipway without a webhook, and the app marks each commit with its build and deploy.\n", repo)
		return nil
	}
	if wh.ViaConn {
		fmt.Fprintf(stdout, "Slipway added its webhook to %s through its connection to %s: pushes and\n"+
			"merge or pull requests reach it, and it marks each commit with its build and deploy.\n", repo, wh.Connection)
		return nil
	}
	payload := wh.URL
	if payload == "" {
		payload = "<slipd's public URL>" + wh.Path
	}
	if wh.Provider == "" && strings.HasPrefix(repo, "https://github.com/") {
		wh.Provider = "github" // from a slipd that does not say
	}
	// Each host names the webhook's fields its own way.
	where, urlField, secretField, events := repo+"'s webhook settings", "Payload URL", "Secret", "Pushes and Pull requests"
	switch wh.Provider {
	case "github":
		where, events = repo+"/settings/hooks/new", "Pushes and Pull requests (\"Let me select individual events\")"
	case "gitlab":
		where, urlField, secretField, events = repo+"/-/hooks", "URL", "Secret token", "Push events and Merge request events"
	case "gitea":
		where, urlField, secretField, events = repo+"/settings/hooks (Add webhook → Gitea or Forgejo)", "Target URL", "Secret",
			"Push and Pull Request (\"Custom events\")"
	case "bitbucket":
		where, urlField, events = repo+"/admin/webhooks", "URL", "Repository push; Pull request created, updated, merged and declined"
	}
	fmt.Fprintf(stdout, "Add a webhook at %s:\n\n", where)
	fmt.Fprintf(stdout, "  %-14s %s\n", urlField+":", payload)
	if wh.Provider != "gitlab" && wh.Provider != "bitbucket" {
		fmt.Fprintf(stdout, "  Content type:  %s\n", wh.ContentType)
	}
	fmt.Fprintf(stdout, "  %-14s %s\n", secretField+":", wh.Secret)
	fmt.Fprintf(stdout, "  Events:        %s\n\n", events)
	fmt.Fprintf(stdout, "Each push then builds and deploys every service of %s built from the pushed\n"+
		"branch, in every environment; one webhook per repository is enough. With previews\n"+
		"on, each pull request into %s gets a preview: slip previews enable --project %s --domain <domain>\n",
		*project, wh.Branch, *project)
	if wh.URL == "" {
		fmt.Fprintln(stdout, "\nslipd has no public URL yet. Start it with --hooks-addr :8080 and --public-url\n"+
			"https://<host that reaches it>, and put HTTPS in front of the hooks listener.")
	}
	if !wh.TokenSet && wh.Connection == "" {
		fmt.Fprintln(stdout, "\nWith a token, Slipway also marks each commit with its build and deploy status:\n"+
			"  echo $GITHUB_TOKEN | slip run ... --git-token-stdin")
		if wh.Provider != "github" {
			fmt.Fprintln(stdout, "Or connect the host once, and Slipway adds the webhook itself: slip git connect --help")
		}
	}
	return nil
}

func nodesBuilder(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("nodes builder", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip nodes builder [--cpus N] [--memory SIZE] [--off] NODE

Makes a server a builder: it runs BuildKit and builds the services built from
git that run on it. The limits cap all builds together; by default they are
half the server's cores and memory. --off stops it being a builder, once no
service built from git runs on it.

Flags:
`)
		fs.PrintDefaults()
	}
	cpus := fs.Float64("cpus", 0, "CPU cores all builds together may use, such as 2")
	memory := fs.String("memory", "", "memory all builds together may use, such as 4g")
	off := fs.Bool("off", false, "stop the server being a builder")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("nodes builder needs exactly one server")
	}
	path := "/api/v1/nodes/" + url.PathEscape(fs.Arg(0)) + "/builder"
	if *off {
		if *cpus != 0 || *memory != "" {
			return errors.New("--off takes no limits")
		}
		if err := c.do(http.MethodDelete, path, nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s is no longer a builder. Its BuildKit container is removed; the build cache is kept.\n", fs.Arg(0))
		return nil
	}
	body := map[string]int64{}
	if *cpus < 0 {
		return errors.New("--cpus cannot be negative")
	}
	if *cpus > 0 {
		body["cpu_millis"] = int64(*cpus * 1000)
	}
	if *memory != "" {
		n, err := parseBytes(*memory)
		if err != nil {
			return err
		}
		body["memory_bytes"] = n
	}
	if err := c.do(http.MethodPut, path, body, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s is a builder (%s). Build a service on it with: slip run --name web --git https://github.com/you/app\n",
		fs.Arg(0), builderLimits(body["cpu_millis"], body["memory_bytes"]))
	return nil
}

func builderLimits(cpuMillis, memory int64) string {
	cpu, mem := "half the cores", "half the memory"
	if cpuMillis > 0 {
		cpu = strconv.FormatFloat(float64(cpuMillis)/1000, 'f', -1, 64) + " CPU"
	}
	if memory > 0 {
		mem = formatBytes(memory)
	}
	return cpu + ", " + mem
}

func formatBytes(n int64) string {
	switch {
	case n%(1<<30) == 0:
		return fmt.Sprintf("%dg", n>>30)
	case n%(1<<20) == 0:
		return fmt.Sprintf("%dm", n>>20)
	}
	return strconv.FormatInt(n, 10)
}

// shortRepo is a repository URL without its scheme and .git.
func shortRepo(repo string) string {
	return strings.TrimSuffix(strings.TrimPrefix(repo, "https://"), ".git")
}
