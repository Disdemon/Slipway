package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// withQuery adds q to a path that may already have a query.
func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	if strings.Contains(path, "?") {
		return path + "&" + q.Encode()
	}
	return path + "?" + q.Encode()
}

type logsView struct {
	Logs           string `json:"logs"`
	ContainerState string `json:"container_state"`
	FailedDeploy   int    `json:"failed_deploy"`
	FailedLogs     string `json:"failed_logs"`
}

// followPolls stops slip logs --follow after this many polls; 0 means
// never. Tests set it.
var followPolls = 0

const logsUsage = `usage: slip logs [--project P] [--environment E] [--lines N] [-f] [--failed] <name>
       slip logs [--since 2h] [--until T] [--grep TEXT] [--field k=v]... [--http | --all] <name>
  The first shows the running container's output. --since, --until, --grep,
  --field, --http and --all search the stored logs instead, which keep the
  lines of replaced containers too.`

// logsCommand prints the end of a service's output, or searches its stored
// logs: slip logs.
func logsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, logsUsage)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	lines := fs.Int("lines", 200, "lines from the end, up to 1000; in a search, the most matches")
	failed := fs.Bool("failed", false, "show the output of the last failed deploy's container instead")
	follow := fs.Bool("follow", false, "keep printing new lines as they come")
	fs.BoolVar(follow, "f", false, "short for --follow")
	grep := fs.String("grep", "", "only lines containing this text, ignoring case")
	searchLines := fs.Int("search-lines", 0, "with --grep, search only the running container's last N lines (up to 20000)")
	since := fs.String("since", "", "stored lines from this time on: a time, or how long ago such as 2h or 3d")
	until := fs.String("until", "", "stored lines before this time")
	var fields listFlag
	fs.Var(&fields, "field", "only lines with this field, in JSON or logfmt, such as level=error or status>=500 (repeatable)")
	level := fs.String("level", "", "only stored lines at least this bad: error or warn")
	httpLogs := fs.Bool("http", false, "the HTTP requests the edge proxy took for the service")
	all := fs.Bool("all", false, "the service's output and its HTTP requests")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(logsUsage)
	}
	ref := scope.ref(fs.Arg(0))
	stored := *since != "" || *until != "" || len(fields) > 0 || *level != "" || *httpLogs || *all ||
		(*grep != "" && !*follow && !*failed && *searchLines == 0)
	if stored {
		if *follow || *failed || *searchLines != 0 {
			return errors.New("-f, --failed and --search-lines read the running container, not the stored logs")
		}
		source := logstoreSource(*httpLogs, *all)
		return searchStored(c, ref, storedSearch{since: *since, until: *until, grep: *grep, source: source,
			fields: fields, level: *level, lines: *lines}, stdout, stderr)
	}
	q := url.Values{"lines": {fmt.Sprint(*lines)}}
	if *grep != "" {
		q.Set("q", *grep)
		if *searchLines > 0 {
			q.Set("search_lines", fmt.Sprint(*searchLines))
		}
	}
	var logs logsView
	if err := c.do(http.MethodGet, withQuery(ref.path("/logs"), q), nil, &logs); err != nil {
		return err
	}
	if *failed {
		if logs.FailedDeploy == 0 {
			fmt.Fprintf(stderr, "The last deploy of %s did not fail.\n", ref)
			return nil
		}
		fmt.Fprintf(stderr, "Output of the container of failed deploy #%d, which was removed:\n", logs.FailedDeploy)
		fmt.Fprint(stdout, logs.FailedLogs)
		return nil
	}
	if logs.ContainerState == "" {
		fmt.Fprintf(stderr, "%s has no container on its node.\n", ref)
	} else {
		fmt.Fprint(stdout, logs.Logs)
	}
	if logs.FailedDeploy > 0 && !*follow {
		fmt.Fprintf(stderr, "Deploy #%d failed; see its container's output with: slip logs --failed%s %s\n", logs.FailedDeploy, ref.flags(), ref.name)
	}
	if !*follow {
		return nil
	}
	// Ask for what came after the last line seen, until interrupted.
	last := lastStamp(logs.Logs)
	if last == "" {
		last = time.Now().UTC().Format(time.RFC3339Nano)
	}
	q.Set("lines", "1000")
	for i := 0; followPolls == 0 || i < followPolls; i++ {
		time.Sleep(pollInterval)
		q.Set("since", last)
		var more logsView
		if err := c.do(http.MethodGet, withQuery(ref.path("/logs"), q), nil, &more); err != nil {
			fmt.Fprintln(stderr, "slip:", err)
			continue
		}
		fmt.Fprint(stdout, more.Logs)
		if s := lastStamp(more.Logs); s != "" {
			last = s
		}
	}
	return nil
}

// lastStamp is the time the last line of logs starts with.
func lastStamp(logs string) string {
	logs = strings.TrimRight(logs, "\n")
	if i := strings.LastIndexByte(logs, '\n'); i >= 0 {
		logs = logs[i+1:]
	}
	stamp, _, _ := strings.Cut(logs, " ")
	if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
		return ""
	}
	return stamp
}

type diagnosisView struct {
	Number        int    `json:"number"`
	Subject       string `json:"subject"`
	SubjectNumber int    `json:"subject_number"`
	Status        string `json:"status"`
	Prompt        string `json:"prompt"`
	Result        string `json:"result"`
	Message       string `json:"message"`
	Model         string `json:"model"`
	InputTokens   int    `json:"input_tokens"`
	OutputTokens  int    `json:"output_tokens"`
}

func (d diagnosisView) about(service string) string {
	if d.Subject == "service" {
		return service + " as it is now"
	}
	return fmt.Sprintf("%s #%d of %s", d.Subject, d.SubjectNumber, service)
}

// diagnoseTimeout is how long slip diagnose waits for the model.
var diagnoseTimeout = 6 * time.Minute

// diagnoseCommand asks the AI why a service failed: slip diagnose.
func diagnoseCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("diagnose", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	deploy := fs.Int("deploy", 0, "diagnose this deploy")
	build := fs.Int("build", 0, "diagnose this build")
	now := fs.Bool("now", false, "diagnose the service as it is, not a failed deploy or build")
	show := fs.Int("show", 0, "print an earlier diagnosis")
	prompt := fs.Bool("prompt", false, "with --show, print what was sent to the model too")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: slip diagnose [--project P] [--environment E] [--deploy N | --build N | --now] <name>\n       slip diagnose --show N [--prompt] <name>")
	}
	ref := scope.ref(fs.Arg(0))
	if *show > 0 {
		var d diagnosisView
		if err := c.do(http.MethodGet, ref.path(fmt.Sprintf("/diagnoses/%d", *show)), nil, &d); err != nil {
			return err
		}
		return printDiagnosis(d, *prompt, stdout)
	}

	body := map[string]any{}
	switch {
	case *deploy > 0 && *build == 0 && !*now:
		body = map[string]any{"subject": "deploy", "number": *deploy}
	case *build > 0 && *deploy == 0 && !*now:
		body = map[string]any{"subject": "build", "number": *build}
	case *now && *deploy == 0 && *build == 0:
		body = map[string]any{"subject": "service"}
	case *deploy == 0 && *build == 0:
	default:
		return errors.New("give one of --deploy, --build and --now")
	}
	var d diagnosisView
	if err := c.do(http.MethodPost, ref.path("/diagnoses"), body, &d); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "Diagnosing %s (diagnosis #%d)...\n", d.about(ref.String()), d.Number)
	deadline := time.Now().Add(diagnoseTimeout)
	for d.Status == "running" {
		if time.Now().After(deadline) {
			return fmt.Errorf("still running; see it later with: slip diagnose --show %d%s %s", d.Number, ref.flags(), ref.name)
		}
		time.Sleep(pollInterval)
		if err := c.do(http.MethodGet, ref.path(fmt.Sprintf("/diagnoses/%d", d.Number)), nil, &d); err != nil {
			return err
		}
	}
	return printDiagnosis(d, false, stdout)
}

func printDiagnosis(d diagnosisView, withPrompt bool, stdout io.Writer) error {
	if withPrompt && d.Prompt != "" {
		fmt.Fprintf(stdout, "--- Sent to %s, after redaction ---\n%s\n--- Answer ---\n", d.Model, d.Prompt)
	}
	switch d.Status {
	case "running":
		fmt.Fprintf(stdout, "Diagnosis #%d is still running.\n", d.Number)
	case "failed":
		return fmt.Errorf("diagnosis #%d failed: %s", d.Number, d.Message)
	default:
		fmt.Fprintln(stdout, strings.TrimSpace(d.Result))
		fmt.Fprintf(stdout, "\n(%s, %d tokens in, %d out. The diagnosis only read; any fix it proposes waits in: slip ai plans)\n", d.Model, d.InputTokens, d.OutputTokens)
	}
	return nil
}

const aiUsage = `usage:
  slip ai                          Show the AI provider diagnosis uses
  slip ai set [--model M]          Set it; the Anthropic API key is read from standard input
  slip ai rm                       Forget it and its key` + aiActionsUsage

// aiCommand shows or sets the AI provider: slip ai.
func aiCommand(c *client, args []string, stdout, stderr io.Writer) error {
	if ok, err := aiActionsCommand(c, args, stdout, stderr); ok {
		return err
	}
	switch {
	case len(args) == 1 && args[0] == "rm":
		if err := c.do(http.MethodDelete, "/api/v1/ai", nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "AI provider removed, with its key.")
		return nil
	case len(args) > 0 && args[0] == "set":
		fs := flag.NewFlagSet("ai set", flag.ContinueOnError)
		fs.SetOutput(stderr)
		model := fs.String("model", "", "the model to use (default claude-opus-5-5)")
		keep := fs.Bool("keep-key", false, "keep the API key already set instead of reading one")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		key := ""
		if !*keep {
			raw, err := io.ReadAll(io.LimitReader(stdin, 4<<10))
			if err != nil {
				return err
			}
			if key = strings.TrimSpace(string(raw)); key == "" {
				return errors.New("give the API key on standard input, such as: echo $ANTHROPIC_API_KEY | slip ai set")
			}
		}
		var v struct {
			Model string `json:"model"`
		}
		if err := c.do(http.MethodPut, "/api/v1/ai", map[string]any{"provider": "anthropic", "model": *model, "api_key": key}, &v); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Diagnosis uses %s. Anthropic accepted the key.\n", v.Model)
		return nil
	case len(args) != 0:
		return errors.New(aiUsage)
	}
	var v struct {
		Configured bool   `json:"configured"`
		Provider   string `json:"provider"`
		Model      string `json:"model"`
	}
	if err := c.do(http.MethodGet, "/api/v1/ai", nil, &v); err != nil {
		return err
	}
	if !v.Configured {
		fmt.Fprintln(stdout, "No AI provider is set. Add an Anthropic API key with: echo $ANTHROPIC_API_KEY | slip ai set")
		return nil
	}
	fmt.Fprintf(stdout, "Provider: %s\nModel:    %s\nAPI key:  set (never shown)\n", v.Provider, v.Model)
	return nil
}
