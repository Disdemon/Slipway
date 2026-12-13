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

// The project timeline; see docs/adr/0043-project-timeline.md.

type timelineEvent struct {
	At          time.Time  `json:"at"`
	Kind        string     `json:"kind"`
	Environment string     `json:"environment"`
	Service     string     `json:"service"`
	Title       string     `json:"title"`
	Changes     []string   `json:"changes"`
	Status      string     `json:"status"`
	Message     string     `json:"message"`
	Until       *time.Time `json:"until"`
	Actor       string     `json:"actor"`
	Address     string     `json:"address"`
}

func timelineCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("timeline", flag.ContinueOnError)
	fs.SetOutput(stderr)
	project := fs.String("project", "default", "the project")
	env := fs.String("environment", "", "one environment (default all)")
	service := fs.String("service", "", "one service")
	since := fs.Duration("since", 0, "how far back, such as 24h (default the newest 30)")
	limit := fs.Int("limit", 30, "the most events, 1 to 500")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: slip timeline [--project P] [--environment E] [--service S] [--since 24h] [--limit N]")
	}
	q := url.Values{"limit": {fmt.Sprint(*limit)}}
	if *env != "" {
		q.Set("environment", *env)
	}
	if *service != "" {
		q.Set("service", *service)
	}
	if *since > 0 {
		q.Set("since", time.Now().Add(-*since).UTC().Format(time.RFC3339))
	}
	var page struct {
		Events []timelineEvent `json:"events"`
		Next   *time.Time      `json:"next"`
	}
	if err := c.do(http.MethodGet, "/api/v1/projects/"+url.PathEscape(*project)+"/timeline?"+q.Encode(), nil, &page); err != nil {
		return err
	}
	if len(page.Events) == 0 {
		fmt.Fprintf(stdout, "Nothing on %s's timeline yet.\n", *project)
		return nil
	}
	for _, e := range page.Events {
		where := e.Service
		if e.Environment != "" && e.Environment != "production" {
			where = strings.TrimSuffix(e.Environment+"/"+e.Service, "/")
		}
		mark := map[string]string{"failed": "✗", "firing": "!", "pending": "…"}[e.Status]
		if mark == "" {
			mark = "·"
		}
		line := fmt.Sprintf("%s %s  %-14s %s", e.At.Local().Format("Jan 02 15:04"), mark, where, e.Title)
		if e.Kind == "alert" && e.Until != nil {
			line += fmt.Sprintf(" (resolved after %s)", e.Until.Sub(e.At).Round(time.Minute))
		}
		if e.Actor != "" {
			line += "  by " + e.Actor
		}
		fmt.Fprintln(stdout, line)
		if len(e.Changes) > 0 && e.Kind != "alert" {
			fmt.Fprintf(stdout, "%22s%s\n", "", strings.Join(e.Changes, "; "))
		}
		if e.Message != "" && (e.Status == "failed" || e.Status == "skipped" || e.Kind == "alert") {
			fmt.Fprintf(stdout, "%22s%s\n", "", e.Message)
		}
	}
	if page.Next != nil && *since == 0 {
		fmt.Fprintf(stdout, "Older events: slip timeline --project %s --limit %d, or --since 7d\n", *project, min(*limit*2, 500))
	}
	return nil
}
