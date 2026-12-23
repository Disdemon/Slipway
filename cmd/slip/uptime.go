package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Disdemon/Slipway/internal/uptime"
	"github.com/Disdemon/Slipway/internal/version"
)

// slip uptime, slip probes, slip probe and slip status-pages: see
// docs/adr/0041-uptime.md.

const uptimeUsage = `usage:
  slip uptime [--project P]                 Every uptime check and its status
  slip uptime show [--project P] <id>       A check: where it ran from, and its uptime
  slip uptime add [--project P] [--name N] [--keyword K] [--expect STATUS]
                  [--interval 60] [--timeout 10] <url | host:port>
                                            Check an address; host:port is a TCP check.
                                            One behind a password needs --expect 401
  slip uptime set [--project P] [--path /healthz] [--target T] [--expect STATUS]
                  [--keyword K] [--interval S] [--timeout S] [--enable|--disable] <id>
                                            Change a check
  slip uptime rm [--project P] <id>         Remove a check you added

Every public domain of a service gets its own check; change its path or
turn it off with slip uptime set. A check is down when it fails twice in a
row from most of the places that run it: your servers, and probes
(slip probes help).`

const probesUsage = `usage:
  slip probes                     List the probes
  slip probes create <name>       Make a probe and print its token, once
  slip probes rm <name>           Remove a probe; its token stops working

A probe runs your uptime checks from a machine outside your servers:
  SLIP_PROBE_TOKEN=slpp_... slip --server https://slipway.example.com probe`

const statusPagesUsage = `usage:
  slip status-pages               List the status pages and their addresses
  slip incidents                  Open incidents, and those of the last 90 days
  slip incidents open --page ID --title T [--impact minor|major|maintenance]
                      [--status S] --message M
                                  Write an incident on a status page
  slip incidents update [--status S] --message M <id>
                                  Post an update; --status resolved closes it

Statuses are investigating, identified, monitoring and resolved. Make and
edit pages in the dashboard, under Uptime.`

type uptimeCheckView struct {
	ID            int64              `json:"id"`
	Project       string             `json:"project"`
	Environment   string             `json:"environment"`
	Service       string             `json:"service"`
	Domain        string             `json:"domain"`
	Auto          bool               `json:"auto"`
	Name          string             `json:"name"`
	Kind          string             `json:"kind"`
	Target        string             `json:"target"`
	Expected      int                `json:"expected_status"`
	Keyword       string             `json:"keyword"`
	Interval      int                `json:"interval_seconds"`
	Timeout       int                `json:"timeout_seconds"`
	Enabled       bool               `json:"enabled"`
	Status        string             `json:"status"`
	StatusSince   *time.Time         `json:"status_since"`
	LastCheckedAt *time.Time         `json:"last_checked_at"`
	LastLatency   int                `json:"last_latency_ms"`
	LastError     string             `json:"last_error"`
	CertExpiresAt *time.Time         `json:"cert_expires_at"`
	Uptime        map[string]float64 `json:"uptime"`
	Protected     bool               `json:"password_protected,omitempty"`
	Locations     []struct {
		Name       string    `json:"name"`
		At         time.Time `json:"at"`
		OK         bool      `json:"ok"`
		Failing    bool      `json:"failing"`
		Status     int       `json:"status_code"`
		Latency    int       `json:"latency_ms"`
		Error      string    `json:"error"`
		SameServer bool      `json:"same_server"`
	} `json:"locations"`
}

func share(m map[string]float64, k string) string {
	v, ok := m[k]
	if !ok || v < 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f%%", 100*v)
}

func uptimeCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 {
		switch args[0] {
		case "ls", "list", "show", "add", "set", "rm", "help":
			sub, args = args[0], args[1:]
		}
	}
	if sub == "help" {
		fmt.Fprintln(stdout, uptimeUsage)
		return nil
	}
	fs := flag.NewFlagSet("uptime "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "", "the check's project (default: every project to list, default to change)")
	name := fs.String("name", "", "what to call the check")
	keyword := fs.String("keyword", "", "text the page must contain")
	expect := fs.Int("expect", 0, "the HTTP status it must answer (default: any below 400)")
	interval := fs.Int("interval", 0, "seconds between runs, 30 to 3600 (default 60)")
	timeout := fs.Int("timeout", 0, "seconds to wait for an answer, 1 to 60 (default 10)")
	path := fs.String("path", "", "the path to check on the same address, such as /healthz")
	target := fs.String("target", "", "the URL or host:port to check")
	enable := fs.Bool("enable", false, "turn the check on")
	disable := fs.Bool("disable", false, "turn the check off")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	proj := *project
	if proj == "" {
		proj = "default"
	}
	checkPath := func(id string) string {
		return "/api/v1/projects/" + url.PathEscape(proj) + "/uptime/checks/" + url.PathEscape(id)
	}

	switch sub {
	case "", "ls", "list":
		if fs.NArg() != 0 {
			return errors.New(uptimeUsage)
		}
		var out struct {
			Checks []uptimeCheckView `json:"checks"`
		}
		if err := c.do(http.MethodGet, "/api/v1/uptime/checks", nil, &out); err != nil {
			return err
		}
		var list []uptimeCheckView
		for _, ch := range out.Checks {
			if *project == "" || ch.Project == *project {
				list = append(list, ch)
			}
		}
		if *asJSON {
			return json.NewEncoder(stdout).Encode(list)
		}
		if len(list) == 0 {
			fmt.Fprintln(stdout, "No uptime checks yet. Give a service a domain, or: slip uptime add https://example.com")
			return nil
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tPROJECT\tNAME\tSTATUS\tLATENCY\t24H\t30D\tTARGET")
		for _, ch := range list {
			st := ch.Status
			if !ch.Enabled {
				st = "off"
			}
			lat := "-"
			if ch.LastCheckedAt != nil {
				lat = fmt.Sprintf("%dms", ch.LastLatency)
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", ch.ID, ch.Project, ch.Name, st, lat, share(ch.Uptime, "1d"), share(ch.Uptime, "30d"), ch.Target)
		}
		return w.Flush()

	case "show":
		if fs.NArg() != 1 {
			return errors.New(uptimeUsage)
		}
		var ch uptimeCheckView
		if err := c.do(http.MethodGet, checkPath(fs.Arg(0)), nil, &ch); err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(stdout).Encode(ch)
		}
		fmt.Fprintf(stdout, "%s (#%d, %s check of %s)\n", ch.Name, ch.ID, ch.Kind, ch.Target)
		st := ch.Status
		if !ch.Enabled {
			st = "turned off"
		} else if ch.StatusSince != nil {
			st += " since " + ch.StatusSince.Local().Format("2 Jan 15:04")
		}
		fmt.Fprintf(stdout, "Status:   %s\n", st)
		if ch.Protected {
			fmt.Fprintln(stdout, "Password: the domain asks for one, so 401 counts as up; the app behind it is not checked")
		}
		if ch.Service != "" {
			fmt.Fprintf(stdout, "Service:  %s/%s/%s, domain %s\n", ch.Project, ch.Environment, ch.Service, ch.Domain)
		}
		fmt.Fprintf(stdout, "Every:    %ds, timeout %ds", ch.Interval, ch.Timeout)
		if ch.Expected != 0 {
			fmt.Fprintf(stdout, ", expects %d", ch.Expected)
		}
		if ch.Keyword != "" {
			fmt.Fprintf(stdout, ", must contain %q", ch.Keyword)
		}
		fmt.Fprintln(stdout)
		fmt.Fprintf(stdout, "Uptime:   %s (24h)  %s (7d)  %s (30d)  %s (90d)\n", share(ch.Uptime, "1d"), share(ch.Uptime, "7d"), share(ch.Uptime, "30d"), share(ch.Uptime, "90d"))
		if ch.CertExpiresAt != nil {
			fmt.Fprintf(stdout, "TLS:      certificate expires %s\n", ch.CertExpiresAt.Local().Format("2 Jan 2006"))
		}
		if ch.LastError != "" && ch.Status == "down" {
			fmt.Fprintf(stdout, "Error:    %s\n", ch.LastError)
		}
		if len(ch.Locations) == 0 {
			fmt.Fprintln(stdout, "\nNo place has run it lately.")
			return nil
		}
		fmt.Fprintln(stdout)
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "FROM\tLAST RUN\tRESULT\tLATENCY")
		for _, l := range ch.Locations {
			res := "ok"
			if l.Status != 0 {
				res = strconv.Itoa(l.Status)
			}
			if !l.OK {
				res = "failed: " + l.Error
			}
			from := l.Name
			if l.SameServer {
				from += " (serves it)"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%dms\n", from, l.At.Local().Format("15:04:05"), res, l.Latency)
		}
		return w.Flush()

	case "add":
		if fs.NArg() != 1 || set["path"] || set["enable"] || set["disable"] {
			return errors.New(uptimeUsage)
		}
		t := fs.Arg(0)
		kind := "http"
		switch {
		case !strings.Contains(t, "://"):
			kind = "tcp"
			if *keyword != "" || set["expect"] {
				return errors.New("--keyword and --expect are for URLs; host:port is a TCP check")
			}
		case *keyword != "":
			kind = "keyword"
		}
		body := map[string]any{"kind": kind, "target": t, "name": *name, "keyword": *keyword, "expected_status": *expect,
			"interval_seconds": *interval, "timeout_seconds": *timeout}
		var ch uptimeCheckView
		if err := c.do(http.MethodPost, "/api/v1/projects/"+url.PathEscape(proj)+"/uptime/checks", body, &ch); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Added check #%d of %s, every %ds. Its first results come within a minute or two.\n", ch.ID, ch.Target, ch.Interval)
		return nil

	case "set":
		if fs.NArg() != 1 || (*enable && *disable) || (set["path"] && set["target"]) {
			return errors.New(uptimeUsage)
		}
		patch := map[string]any{}
		if set["path"] {
			var cur uptimeCheckView
			if err := c.do(http.MethodGet, checkPath(fs.Arg(0)), nil, &cur); err != nil {
				return err
			}
			u, err := url.Parse(cur.Target)
			if err != nil || cur.Kind == "tcp" {
				return errors.New("--path is for http and keyword checks")
			}
			p := *path
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			u.Path, u.RawQuery = "", ""
			patch["target"] = strings.TrimRight(u.String(), "/") + p
		}
		if set["target"] {
			patch["target"] = *target
		}
		if set["name"] {
			patch["name"] = *name
		}
		if set["keyword"] {
			patch["keyword"] = *keyword
			if *keyword != "" {
				patch["kind"] = "keyword"
			} else {
				patch["kind"] = "http"
			}
		}
		if set["expect"] {
			patch["expected_status"] = *expect
		}
		if set["interval"] {
			patch["interval_seconds"] = *interval
		}
		if set["timeout"] {
			patch["timeout_seconds"] = *timeout
		}
		if *enable || *disable {
			patch["enabled"] = *enable
		}
		if len(patch) == 0 {
			return errors.New(uptimeUsage)
		}
		var ch uptimeCheckView
		if err := c.do(http.MethodPatch, checkPath(fs.Arg(0)), patch, &ch); err != nil {
			return err
		}
		state := "on"
		if !ch.Enabled {
			state = "off"
		}
		fmt.Fprintf(stdout, "Check #%d checks %s every %ds; it is %s.\n", ch.ID, ch.Target, ch.Interval, state)
		return nil

	case "rm":
		if fs.NArg() != 1 {
			return errors.New(uptimeUsage)
		}
		if err := c.do(http.MethodDelete, checkPath(fs.Arg(0)), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed check #%s.\n", fs.Arg(0))
		return nil
	}
	return errors.New(uptimeUsage)
}

func probesCommand(c *client, args []string, stdout io.Writer) error {
	switch {
	case len(args) == 0 || (len(args) == 1 && (args[0] == "ls" || args[0] == "list")):
		var out struct {
			Probes []struct {
				ID          string     `json:"id"`
				Name        string     `json:"name"`
				Prefix      string     `json:"prefix"`
				LastSeenAt  *time.Time `json:"last_seen_at"`
				LastAddress string     `json:"last_address"`
			} `json:"probes"`
		}
		if err := c.do(http.MethodGet, "/api/v1/uptime/probes", nil, &out); err != nil {
			return err
		}
		if len(out.Probes) == 0 {
			fmt.Fprintln(stdout, "No probes. Your servers check each other; add a probe to check from outside them: slip probes create <name>")
			return nil
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tTOKEN\tLAST SEEN\tFROM")
		for _, p := range out.Probes {
			seen := "never"
			if p.LastSeenAt != nil {
				seen = p.LastSeenAt.Local().Format("2 Jan 15:04:05")
			}
			fmt.Fprintf(w, "%s\t%s...\t%s\t%s\n", p.Name, p.Prefix, seen, p.LastAddress)
		}
		return w.Flush()
	case len(args) == 2 && args[0] == "create":
		var p struct {
			Name  string `json:"name"`
			Token string `json:"token"`
		}
		if err := c.do(http.MethodPost, "/api/v1/uptime/probes", map[string]string{"name": args[1]}, &p); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Probe %s made. Its token, shown only now:\n\n  %s\n\nRun it on any machine that can reach this server:\n\n", p.Name, p.Token)
		fmt.Fprintf(stdout, "  SLIP_PROBE_TOKEN=%s slip --server %s probe\n\nor with Docker:\n\n", p.Token, c.base)
		fmt.Fprintf(stdout, "  docker run -d --restart unless-stopped -e SLIP_PROBE_TOKEN=%s ghcr.io/disdemon/slip-probe --server %s probe\n", p.Token, c.base)
		return nil
	case len(args) == 2 && args[0] == "rm":
		if err := c.do(http.MethodDelete, "/api/v1/uptime/probes/"+url.PathEscape(args[1]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed probe %s.\n", args[1])
		return nil
	case len(args) == 1 && args[0] == "help":
		fmt.Fprintln(stdout, probesUsage)
		return nil
	}
	return errors.New(probesUsage)
}

// probeRun runs uptime checks for slipd until it is stopped: slip probe.
func probeRun(c *client, args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && args[0] == "help" {
		fmt.Fprintln(stdout, probesUsage)
		return nil
	}
	if len(args) != 0 {
		return errors.New(probesUsage)
	}
	token := strings.TrimSpace(os.Getenv("SLIP_PROBE_TOKEN"))
	if !strings.HasPrefix(token, "slpp_") {
		return errors.New("set SLIP_PROBE_TOKEN to the token slip probes create printed")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runProbe(ctx, c, token, stderr)
}

func runProbe(ctx context.Context, c *client, token string, stderr io.Writer) error {
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	// Check the token before going quiet.
	if _, err := probeExchange(ctx, c, token, nil); err != nil {
		return err
	}
	log.Info("probe running", "server", c.base)
	lastErr := ""
	r := &uptime.Runner{
		Checker: &uptime.Checker{UserAgent: uptime.AgentPrefix + version.Version},
		Log:     log,
		Exchange: func(ctx context.Context, results []uptime.Result) ([]uptime.Check, error) {
			checks, err := probeExchange(ctx, c, token, results)
			if err != nil && err.Error() != lastErr && ctx.Err() == nil {
				log.Warn("could not reach slipd; results are kept until it answers", "err", err)
			}
			if err == nil && lastErr != "" {
				log.Info("reached slipd again")
			}
			lastErr = ""
			if err != nil {
				lastErr = err.Error()
			}
			return checks, err
		},
	}
	r.Run(ctx)
	return nil
}

func probeExchange(ctx context.Context, c *client, token string, results []uptime.Result) ([]uptime.Check, error) {
	if results == nil {
		results = []uptime.Result{}
	}
	body, err := json.Marshal(map[string]any{"results": results})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/v1/uptime/probe", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "slip-probe/"+version.Version)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errors.New("slipd does not know this probe token; was the probe removed?")
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("slipd answered %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var out struct {
		Checks []uptime.Check `json:"checks"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out.Checks, nil
}

func statusPagesCommand(c *client, args []string, stdout io.Writer) error {
	if len(args) == 1 && args[0] == "help" {
		fmt.Fprintln(stdout, statusPagesUsage)
		return nil
	}
	if len(args) > 1 || (len(args) == 1 && args[0] != "ls" && args[0] != "list") {
		return errors.New(statusPagesUsage)
	}
	var out struct {
		Pages []struct {
			ID     int64  `json:"id"`
			Slug   string `json:"slug"`
			Title  string `json:"title"`
			Domain string `json:"domain"`
			Groups []struct {
				Components []json.RawMessage `json:"components"`
			} `json:"groups"`
		} `json:"pages"`
	}
	if err := c.do(http.MethodGet, "/api/v1/status-pages", nil, &out); err != nil {
		return err
	}
	if len(out.Pages) == 0 {
		fmt.Fprintln(stdout, "No status pages. Make one in the dashboard, under Uptime.")
		return nil
	}
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tTITLE\tCOMPONENTS\tADDRESS")
	for _, p := range out.Pages {
		n := 0
		for _, g := range p.Groups {
			n += len(g.Components)
		}
		addr := c.base + "/status/" + p.Slug
		if p.Domain != "" {
			addr = "https://" + p.Domain + " (and " + addr + ")"
		}
		fmt.Fprintf(w, "%d\t%s\t%d\t%s\n", p.ID, p.Title, n, addr)
	}
	return w.Flush()
}

func incidentsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 {
		switch args[0] {
		case "ls", "list", "open", "update", "help":
			sub, args = args[0], args[1:]
		}
	}
	if sub == "help" {
		fmt.Fprintln(stdout, statusPagesUsage)
		return nil
	}
	fs := flag.NewFlagSet("incidents "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	page := fs.Int64("page", 0, "the status page's ID, from slip status-pages")
	title := fs.String("title", "", "what is wrong, in a few words")
	impact := fs.String("impact", "", "minor, major (default) or maintenance")
	status := fs.String("status", "", "investigating (default), identified, monitoring or resolved")
	message := fs.String("message", "", "what to tell people")
	if err := fs.Parse(args); err != nil {
		return err
	}
	type incident struct {
		ID         int64      `json:"id"`
		CheckID    int64      `json:"check_id"`
		PageID     int64      `json:"page_id"`
		Title      string     `json:"title"`
		Status     string     `json:"status"`
		Impact     string     `json:"impact"`
		Auto       bool       `json:"auto"`
		StartedAt  time.Time  `json:"started_at"`
		ResolvedAt *time.Time `json:"resolved_at"`
	}
	switch sub {
	case "", "ls", "list":
		if fs.NArg() != 0 {
			return errors.New(statusPagesUsage)
		}
		var out struct {
			Incidents []incident `json:"incidents"`
		}
		if err := c.do(http.MethodGet, "/api/v1/incidents", nil, &out); err != nil {
			return err
		}
		if len(out.Incidents) == 0 {
			fmt.Fprintln(stdout, "No incidents in the last 90 days.")
			return nil
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tSTARTED\tSTATUS\tIMPACT\tTITLE")
		for _, in := range out.Incidents {
			t := in.Title
			if in.Auto {
				t += " (from check #" + strconv.FormatInt(in.CheckID, 10) + ")"
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", in.ID, in.StartedAt.Local().Format("2 Jan 15:04"), in.Status, in.Impact, t)
		}
		return w.Flush()
	case "open":
		if fs.NArg() != 0 || *page == 0 || *title == "" || *message == "" {
			return errors.New(statusPagesUsage)
		}
		var in incident
		if err := c.do(http.MethodPost, "/api/v1/status-pages/"+strconv.FormatInt(*page, 10)+"/incidents",
			map[string]string{"title": *title, "impact": *impact, "status": *status, "message": *message}, &in); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Incident #%d is on the page: %s (%s).\n", in.ID, in.Title, in.Status)
		return nil
	case "update":
		if fs.NArg() != 1 || *message == "" {
			return errors.New(statusPagesUsage)
		}
		var in incident
		if err := c.do(http.MethodPost, "/api/v1/incidents/"+url.PathEscape(fs.Arg(0))+"/updates",
			map[string]string{"status": *status, "message": *message}, &in); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Incident #%d is %s.\n", in.ID, in.Status)
		return nil
	}
	return errors.New(statusPagesUsage)
}
