package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/tabwriter"
	"time"
)

// Restore drills and point-in-time recovery; see
// docs/adr/0042-restore-drills-and-pitr.md.

const drillsUsage = `usage:
  slip drills [--project P] [--environment E] <name>          List a database's restore drills
  slip drills now [...] <name> [backup]                        Restore its newest backup (or one) into a
                                                               throwaway copy and check it
  slip drills schedule [...] [--every daily|weekly|off] [--at HH:MM] [--check SQL] <name>
                                                               When drills run (UTC), and a query that must
                                                               return true or a number above 0`

type drillService struct {
	Drill *struct {
		Schedule string `json:"schedule"`
		At       string `json:"at"`
		Check    string `json:"check"`
	} `json:"drill"`
	LastDrill *struct {
		Number   int        `json:"number"`
		Status   string     `json:"status"`
		Backup   int        `json:"backup"`
		Message  string     `json:"message"`
		Verified *time.Time `json:"verified"`
	} `json:"last_drill"`
}

func drillsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 {
		switch args[0] {
		case "now", "schedule", "help":
			sub, args = args[0], args[1:]
		}
	}
	if sub == "help" {
		fmt.Fprintln(stdout, drillsUsage)
		return nil
	}
	fs := flag.NewFlagSet("drills "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	every := fs.String("every", "", "daily, weekly, or off")
	at := fs.String("at", "", "the hour drills start, in UTC, such as 04:00")
	check := fs.String("check", "", "a query run against the restored copy; - clears it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 || (fs.NArg() == 2 && sub != "now") {
		return errors.New(drillsUsage)
	}
	ref := scope.ref(fs.Arg(0))
	switch sub {
	case "now":
		body := map[string]any{}
		if fs.NArg() == 2 {
			n := 0
			if _, err := fmt.Sscanf(strings.TrimPrefix(fs.Arg(1), "#"), "%d", &n); err != nil || n < 1 {
				return fmt.Errorf("%q is not a backup number", fs.Arg(1))
			}
			body["backup"] = n
		}
		var b backupView
		if err := c.do(http.MethodPost, ref.path("/drills"), body, &b); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Drill #%d restores backup #%d of %s into a throwaway copy. Follow it with: slip drills%s %s\n",
			b.Number, b.RestoreOf, ref, ref.flags(), ref.name)
		return nil
	case "schedule":
		var cur drillService
		if err := c.do(http.MethodGet, ref.path(""), nil, &cur); err != nil {
			return err
		}
		body := map[string]any{"schedule": *every, "at": *at, "check": *check}
		if cur.Drill != nil {
			// Keep what was not given.
			if *every == "" {
				body["schedule"] = cur.Drill.Schedule
			}
			if *at == "" {
				body["at"] = cur.Drill.At
			}
			if *check == "" {
				body["check"] = cur.Drill.Check
			}
		}
		if *check == "-" {
			body["check"] = ""
		}
		var svc drillService
		if err := c.do(http.MethodPut, ref.path("/drill"), body, &svc); err != nil {
			return err
		}
		d := svc.Drill
		if d == nil || d.Schedule == "off" {
			fmt.Fprintf(stdout, "%s is drilled only when asked: slip drills now%s %s\n", ref, ref.flags(), ref.name)
			return nil
		}
		fmt.Fprintf(stdout, "%s is drilled %s from %s UTC.\n", ref, d.Schedule, d.At)
		if d.Check != "" {
			fmt.Fprintf(stdout, "Each drill also runs: %s\n", d.Check)
		}
		return nil
	}

	var svc drillService
	if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
		return err
	}
	var resp struct {
		Backups []struct {
			backupView
			Counts *struct {
				Objects int64 `json:"objects"`
				Rows    int64 `json:"rows"`
			} `json:"counts"`
		} `json:"backups"`
	}
	if err := c.do(http.MethodGet, ref.path("/backups"), nil, &resp); err != nil {
		return err
	}
	switch l := svc.LastDrill; {
	case l != nil && l.Verified != nil:
		fmt.Fprintf(stdout, "Last verified restore: %s.\n", l.Verified.Local().Format(time.DateTime))
	default:
		fmt.Fprintln(stdout, "No restore has been verified yet.")
	}
	n := 0
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, b := range resp.Backups {
		if b.Kind != "drill" {
			continue
		}
		if n == 0 {
			fmt.Fprintln(tw, "NUMBER\tBACKUP\tSTATUS\tTRIGGER\tCOUNTED\tCREATED\tNOTE")
		}
		n++
		counted := "-"
		if b.Counts != nil {
			counted = fmt.Sprintf("%d / %d", b.Counts.Objects, b.Counts.Rows)
		}
		fmt.Fprintf(tw, "#%d\t#%d\t%s\t%s\t%s\t%s\t%s\n", b.Number, b.RestoreOf, b.Status, b.Trigger, counted,
			b.CreatedAt.Local().Format(time.DateTime), b.Message)
	}
	if n == 0 {
		fmt.Fprintf(stdout, "No drills yet. Run one with: slip drills now%s %s\n", ref.flags(), ref.name)
		return nil
	}
	return tw.Flush()
}

const pitrUsage = `usage:
  slip pitr [--project P] [--environment E] <name>          How far back a Postgres database can be restored
  slip pitr on [...] [--keep DAYS] <name>                    Ship its write-ahead log (default 7 days)
  slip pitr off [...] <name>                                 Stop; what was shipped expires
  slip pitr restore [...] [--to TIME] [--as NAME] <name>     Restore it, as it was at TIME (RFC 3339; default
                                                             the newest), into a new database beside it
  slip pitr switch --yes [...] <restored>                   Point the services that use the original at the
                                                             restored database, and redeploy them`

// pitrGap is a time it cannot be restored to; until is nil while it lasts.
type pitrGap struct {
	From  time.Time  `json:"from"`
	Until *time.Time `json:"until"`
}

type pitrView struct {
	On            bool       `json:"on"`
	Keep          int        `json:"keep"`
	From          *time.Time `json:"from"`
	Until         *time.Time `json:"until"`
	Gaps          []pitrGap  `json:"gaps"`
	Pending       int        `json:"pending"`
	OldestPending *time.Time `json:"oldest_pending"`
	Error         string     `json:"error"`
	Segments      int        `json:"segments"`
	Bytes         int64      `json:"bytes"`
	LastShipped   *time.Time `json:"last_shipped"`
}

func pitrCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 {
		switch args[0] {
		case "on", "off", "restore", "switch", "help":
			sub, args = args[0], args[1:]
		}
	}
	if sub == "help" {
		fmt.Fprintln(stdout, pitrUsage)
		return nil
	}
	fs := flag.NewFlagSet("pitr "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	keep := fs.Int("keep", 0, "days back it can restore to, 1 to 35 (default 7)")
	to := fs.String("to", "", "the time to restore to, such as 2026-12-13T09:41:00Z")
	as := fs.String("as", "", "the new database's name (default the original's with the time)")
	yes := fs.Bool("yes", false, "switch without asking (it redeploys the services)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(pitrUsage)
	}
	ref := scope.ref(fs.Arg(0))
	switch sub {
	case "on", "off":
		body := map[string]any{"on": sub == "on"}
		if sub == "on" && *keep != 0 {
			body["keep"] = *keep
		}
		if err := c.do(http.MethodPut, ref.path("/pitr"), body, nil); err != nil {
			return err
		}
		if sub == "off" {
			fmt.Fprintf(stdout, "%s no longer ships its log; it restarts without archiving. What was shipped expires.\n", ref)
			return nil
		}
		fmt.Fprintf(stdout, "%s restarts to ship its write-ahead log; a base backup follows. Check it with: slip pitr%s %s\n",
			ref, ref.flags(), ref.name)
		return nil
	case "restore":
		body := map[string]any{}
		if *to != "" {
			t, err := time.Parse(time.RFC3339, *to)
			if err != nil {
				return fmt.Errorf("--to must be RFC 3339, such as 2026-12-13T09:41:00Z: %w", err)
			}
			body["time"] = t.UTC().Format(time.RFC3339)
		}
		if *as != "" {
			body["name"] = *as
		}
		var svc struct {
			Name string `json:"name"`
		}
		if err := c.do(http.MethodPost, ref.path("/pitr/restore"), body, &svc); err != nil {
			return err
		}
		when := "the newest it can"
		if *to != "" {
			when = *to
		}
		fmt.Fprintf(stdout, "%s is being restored, as of %s, into a new database %s. %s stays as it is.\n"+
			"When it is ready, point its services at it with: slip pitr switch --yes%s %s\n",
			ref, when, svc.Name, ref.name, ref.flags(), svc.Name)
		return nil
	case "switch":
		if !*yes {
			return fmt.Errorf("switching points the services that use the original database at %s and redeploys them; run again with --yes to go ahead", ref)
		}
		var resp struct {
			Switched []string `json:"switched"`
		}
		if err := c.do(http.MethodPost, ref.path("/switch"), nil, &resp); err != nil {
			return err
		}
		if len(resp.Switched) == 0 {
			fmt.Fprintf(stdout, "No service referred to the original database; nothing changed. %s is ready to use.\n", ref)
			return nil
		}
		fmt.Fprintf(stdout, "Now using %s, and redeploying: %s.\nThe original database stays until you remove it.\n", ref, strings.Join(resp.Switched, ", "))
		return nil
	}

	var v pitrView
	if err := c.do(http.MethodGet, ref.path("/pitr"), nil, &v); err != nil {
		return err
	}
	if !v.On && v.Segments == 0 {
		fmt.Fprintf(stdout, "Point-in-time recovery is off for %s. Turn it on with: slip pitr on%s %s\n", ref, ref.flags(), ref.name)
		return nil
	}
	if v.On {
		fmt.Fprintf(stdout, "Point-in-time recovery is on, keeping %d days.\n", v.Keep)
	} else {
		fmt.Fprintln(stdout, "Point-in-time recovery is off; what was shipped is expiring.")
	}
	if v.From != nil && v.Until != nil {
		fmt.Fprintf(stdout, "It can restore to any time from %s to %s.\n", v.From.Local().Format(time.DateTime), v.Until.Local().Format(time.DateTime))
	} else {
		fmt.Fprintln(stdout, "It cannot restore yet: it waits for its first base backup and log.")
	}
	for _, g := range v.Gaps {
		from := g.From.Local().Format(time.DateTime)
		if g.Until != nil {
			fmt.Fprintf(stdout, "Not to a time between %s and %s: part of the log from then is missing.\n", from, g.Until.Local().Format(time.DateTime))
		} else {
			fmt.Fprintf(stdout, "Part of the log after %s is missing. The next base backup, which Slipway makes now, goes on from there.\n", from)
		}
	}
	fmt.Fprintf(stdout, "Shipped: %d segments, %s.", v.Segments, humanSize(v.Bytes))
	if v.LastShipped != nil {
		fmt.Fprintf(stdout, " The newest at %s.", v.LastShipped.Local().Format(time.DateTime))
	}
	fmt.Fprintln(stdout)
	if v.Pending > 0 {
		fmt.Fprintf(stdout, "Waiting to ship: %d segments", v.Pending)
		if v.OldestPending != nil {
			fmt.Fprintf(stdout, ", the oldest from %s", v.OldestPending.Local().Format(time.DateTime))
		}
		fmt.Fprintln(stdout, ".")
	}
	if v.Error != "" {
		fmt.Fprintf(stdout, "Shipping failed: %s\n", v.Error)
	}
	return nil
}
