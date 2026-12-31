package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Disdemon/Slipway/internal/traceview"
)

const tracesUsage = `usage: slip traces [--project P] [--environment E] [--service S]... [flags]
       slip traces [--project P] [--environment E] [--all] <id>
       slip traces on|off [--project P] [--environment E] [--every N] [--language L] <name>...
  The requests that were followed through an environment's apps, and what one of
  them waited for. on and off choose the apps whose requests are followed; each
  is deployed again with it.
  --service S    only those that went through this app (repeatable)
  --since 1h     how far back, or a time (default 1h; they are kept for 3 days)
  --until T      up to when
  --slowest      the slowest first, instead of the newest
  --failed       only those that failed
  --over 500ms   only those that took at least this long
  --grep TEXT    only those whose method and address contain this
  --limit N      how many, up to 200 (default 30)
  --all          with an id: the steps of the app's framework too
  --every N      with on: follow one request in 1, 4, 16, 64 or 256 (default 1)
  --language L   with on: node, python, java or dotnet, or own for an app that
                 records its requests itself (default what its image shows)
  --detach       with on and off: do not wait for the deploys`

// tracesCommand is slip traces. See docs/adr/0122-following-a-request.md.
func tracesCommand(c *client, args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && (args[0] == "on" || args[0] == "off") {
		return switchTraces(c, args[0] == "on", args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("traces", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, tracesUsage) }
	project := fs.String("project", "default", "")
	env := fs.String("environment", "", "")
	var services stringList
	fs.Var(&services, "service", "")
	since := fs.String("since", "1h", "")
	until := fs.String("until", "", "")
	slowest := fs.Bool("slowest", false, "")
	failed := fs.Bool("failed", false, "")
	over := fs.Duration("over", 0, "")
	grep := fs.String("grep", "", "")
	limit := fs.Int("limit", 30, "")
	all := fs.Bool("all", false, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 || fs.Arg(0) == "help" {
		return errors.New(tracesUsage)
	}
	base := "/api/v1/projects/" + url.PathEscape(*project) + "/traces"
	q := url.Values{}
	if *env != "" {
		q.Set("environment", *env)
	}
	if id := fs.Arg(0); id != "" {
		var t traceview.Trace
		if err := c.do(http.MethodGet, withQuery(base+"/"+url.PathEscape(id), q), nil, &t); err != nil {
			return err
		}
		traceview.Write(stdout, t, *all, 1000)
		return nil
	}
	for key, raw := range map[string]string{"since": *since, "until": *until} {
		if raw == "" {
			continue
		}
		t, err := logTime(raw, time.Now())
		if err != nil {
			return fmt.Errorf("--%s: %w", key, err)
		}
		q.Set(key, t.UTC().Format(time.RFC3339Nano))
	}
	q["service"] = services
	q.Set("limit", strconv.Itoa(*limit))
	if *slowest {
		q.Set("sort", "slowest")
	}
	if *failed {
		q.Set("failed", "true")
	}
	if *over > 0 {
		q.Set("min_ms", strconv.FormatInt(over.Milliseconds(), 10))
	}
	if *grep != "" {
		q.Set("q", *grep)
	}
	var found struct {
		Requests []struct {
			ID       string    `json:"id"`
			Service  string    `json:"service"`
			Name     string    `json:"name"`
			Start    time.Time `json:"start"`
			Duration float64   `json:"duration_ms"`
			Status   int       `json:"status"`
			Failed   bool      `json:"failed"`
		} `json:"requests"`
		MoreBefore *time.Time `json:"more_before"`
		Recorders  []struct {
			Service string `json:"service"`
			Problem string `json:"problem"`
			Dropped uint64 `json:"dropped"`
		} `json:"recorders"`
		Unavailable []struct {
			Server string `json:"server"`
			Error  string `json:"error"`
		} `json:"unavailable"`
	}
	if err := c.do(http.MethodGet, withQuery(base, q), nil, &found); err != nil {
		return err
	}
	for _, r := range found.Requests {
		status := "  -"
		if r.Status > 0 {
			status = strconv.Itoa(r.Status)
		} else if r.Failed {
			status = "ERR"
		}
		fmt.Fprintf(stdout, "%s  %s  %9s  %s  %-16s %s\n", r.Start.UTC().Format("2006-01-02T15:04:05Z"), r.ID, traceview.Spell(r.Duration), status, r.Service, traceview.Line(r.Name))
	}
	for _, r := range found.Recorders {
		if r.Problem != "" {
			fmt.Fprintf(stderr, "%s: %s\n", r.Service, r.Problem)
		} else if r.Dropped > 0 {
			fmt.Fprintf(stderr, "%s records more than is kept, so some steps are missing: follow fewer of its requests with slip traces on --every 16 %s\n", r.Service, r.Service)
		}
	}
	for _, u := range found.Unavailable {
		fmt.Fprintf(stderr, "Server %s was not searched: %s\n", u.Server, u.Error)
	}
	switch {
	case len(found.Recorders) == 0 && len(found.Requests) == 0:
		fmt.Fprintln(stderr, "No app here has its requests followed. Turn it on with: slip traces on <name>...")
	case len(found.Requests) == 0:
		fmt.Fprintln(stderr, "No request matches.")
	case found.MoreBefore != nil && !*slowest:
		fmt.Fprintf(stderr, "There are older ones: add --until %s\n", found.MoreBefore.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

// switchTraces turns the following of requests on or off for several apps.
func switchTraces(c *client, on bool, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("traces", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, tracesUsage) }
	scope := addScopeFlags(fs)
	every := fs.Int("every", 1, "")
	language := fs.String("language", "", "")
	detach := fs.Bool("detach", false, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 || !on && (*every != 1 || *language != "") {
		return errors.New(tracesUsage)
	}
	body := map[string]any{"no_trace": true}
	if on {
		trace := map[string]any{}
		if *every != 1 {
			trace["every"] = *every
		}
		if *language != "" {
			trace["language"] = *language
		}
		body = map[string]any{"trace": trace}
	}
	for _, name := range fs.Args() {
		ref := scope.ref(name)
		var svc serviceView
		if err := c.do(http.MethodPatch, ref.path("/settings"), body, &svc); err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
		if err := reportDeploy(c, svc, !*detach, waitTimeout(svc.Spec), stdout); err != nil {
			return err
		}
	}
	return nil
}
