package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maintenanceView is a service's maintenance mode as the API shows it.
type maintenanceView struct {
	Enabled    bool     `json:"enabled"`
	Title      string   `json:"title"`
	Message    string   `json:"message"`
	RetryAfter int      `json:"retry_after_seconds"`
	Allow      []string `json:"allow"`
}

const serviceUsage = `Usage: slip service maintenance on [flags] NAME
       slip service maintenance off NAME
       slip service maintenance show NAME
       slip service sleep --after 15m|never NAME
       slip service wake NAME

Maintenance mode answers a service's domains with a page saying so, status
503 and a Retry-After header, instead of reaching the service. It works while
the containers are down, and nothing is deployed. Uptime checks and alerts
treat it as expected. Addresses you allow still reach the service, so you can
test it; behind Cloudflare's proxy or another proxy, Slipway sees that
proxy's address, not the visitor's.

The title, message, Retry-After and allowlist are kept while it is off.

sleep stops a service once nobody has visited its domains for that long, and
starts it again for the next visitor, who waits meanwhile; nothing is
deployed. Only visits through its domains count: not requests from your other
services, nor work the service does by itself. wake starts it now.

Flags go before NAME:
`

func serviceCommand(c *client, args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && (args[0] == "sleep" || args[0] == "wake") {
		return sleepCommand(c, args, stdout, stderr)
	}
	fs := flag.NewFlagSet("service maintenance", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	title := fs.String("title", "", "the page's title")
	message := fs.String("message", "", "what the page says")
	retry := fs.Duration("retry-after", 0, "when to come back, in the Retry-After header (default 10m)")
	var allow []string
	fs.Func("allow", "an IP address or range that still reaches the service; repeat for more, \"\" for none", func(v string) error {
		allow = append(allow, v)
		return nil
	})
	usage := func() {
		fmt.Fprint(stderr, serviceUsage)
		fs.PrintDefaults()
	}
	fs.Usage = usage
	if len(args) == 0 || args[0] != "maintenance" {
		usage()
		if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
			return nil
		}
		return errors.New("service takes the commands maintenance, sleep and wake")
	}
	args = args[1:]
	if len(args) == 0 || (args[0] != "on" && args[0] != "off" && args[0] != "show") {
		usage()
		return errors.New("say on, off or show")
	}
	mode := args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("give one service name, after the flags")
	}
	ref := scope.ref(fs.Arg(0))
	var svc struct {
		Maintenance *maintenanceView `json:"maintenance"`
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	pageFlags := set["title"] || set["message"] || set["retry-after"] || set["allow"]
	switch mode {
	case "show", "off":
		if pageFlags {
			return errors.New("--title, --message, --retry-after and --allow go with on")
		}
	}
	if mode == "show" {
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		printMaintenance(stdout, ref, svc.Maintenance)
		return nil
	}
	body := map[string]any{"enabled": mode == "on"}
	if set["title"] {
		body["title"] = *title
	}
	if set["message"] {
		body["message"] = *message
	}
	if set["retry-after"] {
		if *retry < time.Second || *retry%time.Second != 0 {
			return fmt.Errorf("--retry-after %s: use whole seconds, such as 90s or 2h", *retry)
		}
		body["retry_after_seconds"] = int(*retry / time.Second)
	}
	if set["allow"] {
		list := []string{}
		for _, a := range allow {
			for _, x := range strings.Split(a, ",") {
				if x = strings.TrimSpace(x); x != "" {
					list = append(list, x)
				}
			}
		}
		body["allow"] = list
	}
	if err := c.do(http.MethodPut, ref.path("/maintenance"), body, &svc); err != nil {
		return err
	}
	printMaintenance(stdout, ref, svc.Maintenance)
	return nil
}

func printMaintenance(w io.Writer, ref svcRef, m *maintenanceView) {
	if m == nil || !m.Enabled {
		fmt.Fprintf(w, "%s is not in maintenance mode.\n", ref)
		return
	}
	fmt.Fprintf(w, "%s is in maintenance mode: its domains answer 503.\n", ref)
	if m.Title != "" {
		fmt.Fprintf(w, "Title:       %s\n", m.Title)
	}
	if m.Message != "" {
		fmt.Fprintf(w, "Message:     %s\n", strings.ReplaceAll(m.Message, "\n", "\n             "))
	}
	if m.RetryAfter > 0 {
		fmt.Fprintf(w, "Retry after: %s\n", time.Duration(m.RetryAfter)*time.Second)
	}
	if len(m.Allow) > 0 {
		fmt.Fprintf(w, "Allowed:     %s\n", strings.Join(m.Allow, ", "))
	}
}
