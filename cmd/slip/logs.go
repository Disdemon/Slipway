package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// Stored logs and log drains: slip logs with a search, slip log-settings and
// slip drains. See docs/adr/0051-stored-logs.md.

// logTime reads --since and --until: a time, or how long ago, such as 30m,
// 2h or 3d.
func logTime(s string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	ago, err := time.ParseDuration(s)
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		n, err = strconv.Atoi(days)
		ago = time.Duration(n) * 24 * time.Hour
	}
	if err != nil || ago < 0 {
		return time.Time{}, fmt.Errorf("%q is not a time such as 2026-12-11T10:00:00Z, or how long ago such as 30m, 2h or 3d", s)
	}
	return now.Add(-ago), nil
}

type logSearchView struct {
	Entries []struct {
		Time   time.Time `json:"time"`
		Stream string    `json:"stream"`
		Server string    `json:"server"`
		Line   string    `json:"line"`
	} `json:"entries"`
	MoreBefore  *time.Time `json:"more_before"`
	Unavailable []struct {
		Server string `json:"server"`
		Error  string `json:"error"`
	} `json:"unavailable"`
	Damaged []struct {
		Server string `json:"server"`
		Error  string `json:"error"`
	} `json:"damaged"`
}

// logstoreSource is which lines a search reads: the containers' output
// unless asked for requests too or instead.
func logstoreSource(httpLogs, all bool) string {
	switch {
	case all:
		return "all"
	case httpLogs:
		return "http"
	}
	return "app"
}

// storedSearch is what slip logs asks the stored logs for.
type storedSearch struct {
	since, until, grep, source, level string
	fields                            []string
	lines                             int
}

// searchStored prints a service's stored lines that match.
func searchStored(c *client, ref svcRef, s storedSearch, stdout, stderr io.Writer) error {
	q := url.Values{"limit": {strconv.Itoa(s.lines)}}
	for key, raw := range map[string]string{"since": s.since, "until": s.until} {
		if raw == "" {
			continue
		}
		t, err := logTime(raw, time.Now())
		if err != nil {
			return fmt.Errorf("--%s: %w", key, err)
		}
		q.Set(key, t.UTC().Format(time.RFC3339Nano))
	}
	if s.grep != "" {
		q.Set("q", s.grep)
	}
	if s.source != "" {
		q.Set("source", s.source)
	}
	if s.level != "" {
		q.Set("level", s.level)
	}
	q["field"] = s.fields
	var found logSearchView
	if err := c.do(http.MethodGet, withQuery(ref.path("/logs/search"), q), nil, &found); err != nil {
		return err
	}
	servers := map[string]bool{}
	for _, e := range found.Entries {
		servers[e.Server] = true
	}
	for _, e := range found.Entries {
		line := e.Line
		if e.Stream == "http" {
			line = requestLine(line)
		}
		if len(servers) > 1 {
			line = "[" + e.Server + "] " + line
		}
		fmt.Fprintf(stdout, "%s %s\n", e.Time.UTC().Format("2006-01-02T15:04:05.000Z"), line)
	}
	for _, u := range found.Unavailable {
		fmt.Fprintf(stderr, "Server %s was not searched: %s\n", u.Server, u.Error)
	}
	for _, d := range found.Damaged {
		fmt.Fprintf(stderr, "Server %s: %s\n", d.Server, d.Error)
	}
	if found.MoreBefore != nil {
		fmt.Fprintf(stderr, "There may be older lines: add --until %s\n", found.MoreBefore.UTC().Format(time.RFC3339Nano))
	} else if len(found.Entries) == 0 {
		fmt.Fprintf(stderr, "No stored lines of %s match.\n", ref)
	}
	return nil
}

// requestLine shows a stored HTTP request on one line.
func requestLine(line string) string {
	var r struct {
		Method     string  `json:"method"`
		Host       string  `json:"host"`
		Path       string  `json:"path"`
		Status     int     `json:"status"`
		DurationMS float64 `json:"duration_ms"`
		IP         string  `json:"ip"`
	}
	if json.Unmarshal([]byte(line), &r) != nil || r.Method == "" {
		return line
	}
	return fmt.Sprintf("%d %s %s%s %.1fms %s", r.Status, r.Method, r.Host, r.Path, r.DurationMS, r.IP)
}

const logSettingsUsage = `usage: slip log-settings [--retention-days N] [--max-mb N] [--http-logs on|off]
  Without flags, shows how servers store logs and what each holds.
  --retention-days N  keep lines this many days, 1 to 90 (default 7)
  --max-mb N          the most disk stored logs take on a server (default 1024)
  --http-logs on|off  record the requests to services' domains`

type logSettingsView struct {
	RetentionDays int  `json:"retention_days"`
	MaxMB         int  `json:"max_mb"`
	HTTPLogs      bool `json:"http_logs"`
	Servers       []struct {
		Server    string     `json:"server"`
		Connected bool       `json:"connected"`
		Bytes     uint64     `json:"bytes"`
		Oldest    *time.Time `json:"oldest"`
		Dropped   uint64     `json:"dropped"`
		Error     string     `json:"error"`
	} `json:"servers"`
}

func logSettingsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("log-settings", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, logSettingsUsage) }
	days := fs.Int("retention-days", 0, "")
	maxMB := fs.Int("max-mb", 0, "")
	httpLogs := fs.String("http-logs", "", "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || (*httpLogs != "" && *httpLogs != "on" && *httpLogs != "off") {
		return errors.New(logSettingsUsage)
	}
	var v logSettingsView
	if err := c.do(http.MethodGet, "/api/v1/log-settings", nil, &v); err != nil {
		return err
	}
	if *days != 0 || *maxMB != 0 || *httpLogs != "" {
		if *days != 0 {
			v.RetentionDays = *days
		}
		if *maxMB != 0 {
			v.MaxMB = *maxMB
		}
		if *httpLogs != "" {
			v.HTTPLogs = *httpLogs == "on"
		}
		req := map[string]any{"retention_days": v.RetentionDays, "max_mb": v.MaxMB, "http_logs": v.HTTPLogs}
		if err := c.do(http.MethodPut, "/api/v1/log-settings", req, &v); err != nil {
			return err
		}
	}
	on := "off"
	if v.HTTPLogs {
		on = "on"
	}
	fmt.Fprintf(stdout, "Logs are kept %d days, at most %d MB on each server. HTTP request logs are %s.\n", v.RetentionDays, v.MaxMB, on)
	if len(v.Servers) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SERVER\tSTORED\tOLDEST\tPROBLEM")
	for _, s := range v.Servers {
		oldest, problem := "-", s.Error
		if s.Oldest != nil {
			oldest = s.Oldest.Local().Format("2006-01-02 15:04")
		}
		if s.Dropped > 0 {
			problem = strings.TrimSpace(fmt.Sprintf("%d lines not stored %s", s.Dropped, problem))
		}
		if !s.Connected {
			problem = "not connected"
		}
		fmt.Fprintf(tw, "%s\t%.1f MB\t%s\t%s\n", s.Server, float64(s.Bytes)/(1<<20), oldest, problem)
	}
	return tw.Flush()
}

const drainsUsage = `usage: slip drains [ls]
       slip drains add [--name N] [--header "Name: value"]... [--format ndjson|json]
                       [--app] [--http] [--project P]... <url>
       slip drains test <id>
       slip drains rm <id>
  A drain posts new log lines to a URL. Without --app and --http it gets both
  the containers' output and HTTP request logs; without --project, of every
  project. Plain http is only allowed to this server or a private address.`

func drainsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) == 0 || (len(args) == 1 && args[0] == "ls"):
		return listDrains(c, stdout)
	case args[0] == "add":
		fs := flag.NewFlagSet("drains add", flag.ContinueOnError)
		fs.SetOutput(stderr)
		fs.Usage = func() { fmt.Fprintln(stderr, drainsUsage) }
		name := fs.String("name", "", "")
		format := fs.String("format", "", "")
		app := fs.Bool("app", false, "")
		httpLogs := fs.Bool("http", false, "")
		var headers, projects listFlag
		fs.Var(&headers, "header", "")
		fs.Var(&projects, "project", "")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New(drainsUsage)
		}
		h := map[string]string{}
		for _, raw := range headers {
			key, value, ok := strings.Cut(raw, ":")
			if !ok {
				return fmt.Errorf("--header %q: write it as \"Name: value\"", raw)
			}
			h[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
		req := map[string]any{"name": *name, "url": fs.Arg(0), "headers": h, "format": *format,
			"app": *app, "http": *httpLogs, "projects": []string(projects)}
		var out struct {
			ID string `json:"id"`
		}
		if err := c.do(http.MethodPost, "/api/v1/log-drains", req, &out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Log drain %s added. Send a test with: slip drains test %s\n", out.ID, out.ID)
		return nil
	case args[0] == "rm" && len(args) == 2:
		if err := c.do(http.MethodDelete, "/api/v1/log-drains/"+url.PathEscape(args[1]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Log drain %s removed.\n", args[1])
		return nil
	case args[0] == "test" && len(args) == 2:
		var out struct {
			Servers []struct {
				Server string `json:"server"`
				Error  string `json:"error"`
			} `json:"servers"`
		}
		if err := c.do(http.MethodPost, "/api/v1/log-drains/"+url.PathEscape(args[1])+"/test", nil, &out); err != nil {
			return err
		}
		failed := 0
		for _, s := range out.Servers {
			result := "delivered"
			if s.Error != "" {
				result, failed = s.Error, failed+1
			}
			fmt.Fprintf(stdout, "%s: %s\n", s.Server, result)
		}
		if failed > 0 {
			return fmt.Errorf("the test line did not arrive from %d of %d servers", failed, len(out.Servers))
		}
		return nil
	}
	return errors.New(drainsUsage)
}

func listDrains(c *client, stdout io.Writer) error {
	var out struct {
		Drains []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			URL     string `json:"url"`
			App     bool   `json:"app"`
			HTTP    bool   `json:"http"`
			Servers []struct {
				Server  string `json:"server"`
				Error   string `json:"error"`
				Dropped uint64 `json:"dropped"`
			} `json:"servers"`
		} `json:"drains"`
	}
	if err := c.do(http.MethodGet, "/api/v1/log-drains", nil, &out); err != nil {
		return err
	}
	if len(out.Drains) == 0 {
		fmt.Fprintln(stdout, "No log drains. Add one with: slip drains add https://logs.example.com/ingest")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSENDS TO\tGETS\tPROBLEM")
	for _, d := range out.Drains {
		gets := "app, http"
		switch {
		case !d.App:
			gets = "http"
		case !d.HTTP:
			gets = "app"
		}
		var problems []string
		for _, s := range d.Servers {
			if s.Error != "" {
				problems = append(problems, s.Server+": "+s.Error)
			} else if s.Dropped > 0 {
				problems = append(problems, fmt.Sprintf("%s: %d lines dropped", s.Server, s.Dropped))
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", d.ID, d.Name, d.URL, gets, strings.Join(problems, "; "))
	}
	return tw.Flush()
}
