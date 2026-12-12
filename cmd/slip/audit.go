package main

import (
	"encoding/json"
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

const auditUsage = `usage:
  slip audit [filters] [--limit N] [--json]     The audit log, newest first
  slip audit export [filters] [--format csv|json] [-o FILE]
                                                Export it; to standard output without -o
  slip audit verify                             Check that no entry was changed or removed
  slip audit retention [DAYS]                   Show or set how long entries are kept (0: for good)

Filters:
  --actor TEXT      part of a user's email or an API token's name
  --action A        an action such as service.env.set, or a prefix such as service.
  --project P       one project's entries
  --since T         from a time (2026-12-01T00:00:00Z) or a while ago (24h, 7d)
  --until T         before a time, or a while ago
`

type auditEntry struct {
	Seq         int64           `json:"seq"`
	At          time.Time       `json:"at"`
	ActorKind   string          `json:"actor_kind"`
	Actor       string          `json:"actor"`
	Token       string          `json:"token"`
	Address     string          `json:"address"`
	Action      string          `json:"action"`
	Project     string          `json:"project"`
	Environment string          `json:"environment"`
	Target      string          `json:"target"`
	Status      int             `json:"status"`
	Details     json.RawMessage `json:"details"`
}

// auditCommand lists, exports and checks the audit log: slip audit.
func auditCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "help":
		fmt.Fprint(stdout, auditUsage)
		return nil
	case "verify":
		if len(args) != 0 {
			return errors.New(auditUsage)
		}
		var v struct {
			OK       bool   `json:"ok"`
			Checked  int64  `json:"checked"`
			From     int64  `json:"from"`
			Head     int64  `json:"head"`
			BrokenAt int64  `json:"broken_at"`
			Problem  string `json:"problem"`
		}
		if err := c.do(http.MethodGet, "/api/v1/audit/verify", nil, &v); err != nil {
			return err
		}
		if !v.OK {
			return fmt.Errorf("the audit log does not check out at entry %d: %s", v.BrokenAt, v.Problem)
		}
		if v.Checked == 0 {
			fmt.Fprintln(stdout, "The audit log checks out; it has no entries yet.")
			return nil
		}
		fmt.Fprintf(stdout, "The audit log checks out: entries %d to %d (%d checked).\n", v.From, v.Head, v.Checked)
		return nil
	case "retention":
		switch len(args) {
		case 0:
			var v struct {
				RetentionDays int `json:"retention_days"`
			}
			if err := c.do(http.MethodGet, "/api/v1/audit/settings", nil, &v); err != nil {
				return err
			}
			if v.RetentionDays == 0 {
				fmt.Fprintln(stdout, "Audit entries are kept for good.")
			} else {
				fmt.Fprintf(stdout, "Audit entries are kept for %d days.\n", v.RetentionDays)
			}
			return nil
		case 1:
			days, err := strconv.Atoi(strings.TrimSuffix(args[0], "d"))
			if err != nil {
				return fmt.Errorf("%q is not a number of days", args[0])
			}
			if err := c.do(http.MethodPut, "/api/v1/audit/settings", map[string]int{"retention_days": days}, nil); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "Audit retention set.")
			return nil
		}
		return errors.New(auditUsage)
	case "", "export":
	default:
		return fmt.Errorf("unknown audit command %q\n\n%s", sub, auditUsage)
	}

	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, auditUsage) }
	actor := fs.String("actor", "", "")
	action := fs.String("action", "", "")
	project := fs.String("project", "", "")
	since := fs.String("since", "", "")
	until := fs.String("until", "", "")
	limit := fs.Int("limit", 0, "")
	asJSON := fs.Bool("json", false, "")
	format := fs.String("format", "csv", "")
	output := fs.String("o", "", "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(auditUsage)
	}
	q := url.Values{}
	for k, v := range map[string]string{"actor": *actor, "action": *action, "project": *project} {
		if v != "" {
			q.Set(k, v)
		}
	}
	for k, v := range map[string]string{"since": *since, "until": *until} {
		if v == "" {
			continue
		}
		t, err := auditTime(v, time.Now())
		if err != nil {
			return fmt.Errorf("--%s: %w", k, err)
		}
		q.Set(k, t.UTC().Format(time.RFC3339))
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}

	if sub == "export" {
		q.Set("format", *format)
		var w io.Writer = stdout
		if *output != "" {
			f, err := os.Create(*output)
			if err != nil {
				return err
			}
			defer f.Close()
			w = f
		}
		if err := c.do(http.MethodGet, "/api/v1/audit/export?"+q.Encode(), nil, w); err != nil {
			return err
		}
		if *output != "" {
			fmt.Fprintf(stderr, "Exported to %s.\n", *output)
		}
		return nil
	}

	if *limit == 0 {
		q.Set("limit", "50")
	}
	var page struct {
		Entries []auditEntry `json:"entries"`
		Next    int64        `json:"next"`
	}
	if *asJSON {
		return c.do(http.MethodGet, "/api/v1/audit?"+q.Encode(), nil, stdout)
	}
	if err := c.do(http.MethodGet, "/api/v1/audit?"+q.Encode(), nil, &page); err != nil {
		return err
	}
	if len(page.Entries) == 0 {
		fmt.Fprintln(stdout, "No audit entries.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tWHEN\tWHO\tACTION\tWHAT\tSTATUS\tFROM")
	for _, e := range page.Entries {
		who := e.Actor
		switch {
		case e.Token != "":
			who += " (token " + e.Token + ")"
		case e.ActorKind == "anonymous":
			who += " (not signed in)"
		}
		var parts []string
		for _, p := range []string{e.Project, e.Environment, e.Target} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		what := strings.Join(parts, "/")
		status := "-"
		if e.Status != 0 {
			status = strconv.Itoa(e.Status)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Seq, e.At.Local().Format("2006-01-02 15:04:05"), who, e.Action,
			what, status, e.Address)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if page.Next != 0 {
		fmt.Fprintln(stdout, "More with --limit, or narrow it with --since, --action or --project.")
	}
	return nil
}

// auditTime reads a time, or a while before now such as 24h or 7d.
func auditTime(s string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n >= 0 {
			return now.AddDate(0, 0, -n), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("%q is not a time such as 2026-12-01T00:00:00Z or a while ago such as 24h or 7d", s)
}
