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

	"github.com/Disdemon/Slipway/internal/state"
)

// Known holes in images; see docs/adr/0107-image-scanning.md.

type scanView struct {
	state.ScanSettings
	Scanning bool             `json:"scanning"`
	Scan     *state.ImageScan `json:"scan"`
}

func scanCommand(c *client, args []string, stdout, stderr io.Writer) error {
	accept := len(args) > 0 && args[0] == "accept"
	name := "scan"
	if accept {
		args, name = args[1:], "scan accept"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip scan [--project P] [--environment E] [--now] [--all] [--deploy N] NAME
       slip scan accept [--undo] [--deploy N] NAME HOLE...

Lists the known holes in the image a service runs: those that have a fix, or
with --all every one. An admin turns image scanning on in Settings.

slip scan accept says that this service lives with some holes, such as
CVE-2024-1234. They no longer count or stop a deployment. With --deploy, a
deployment the scan stopped is tried again.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	deploy := fs.Int("deploy", 0, "the image of this deployment (default the version that runs)")
	var now, all, undo *bool
	if accept {
		undo = fs.Bool("undo", false, "no longer accept the holes")
	} else {
		now = fs.Bool("now", false, "look again first, and wait for the result")
		all = fs.Bool("all", false, "also list holes that have no fix yet")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 || !accept && fs.NArg() > 1 {
		fs.Usage()
		return errors.New(name + " needs a service name")
	}
	ref := scope.ref(fs.Arg(0))
	if accept {
		if fs.NArg() < 2 {
			return errors.New("name the holes to accept, such as CVE-2024-1234")
		}
		body := map[string]any{"holes": fs.Args()[1:], "accept": !*undo}
		if *deploy > 0 {
			body["deploy"] = *deploy
		}
		if err := c.do(http.MethodPost, ref.path("/scan/accept"), body, nil); err != nil {
			return err
		}
		did := "accepted"
		if *undo {
			did = "no longer accepted"
		}
		fmt.Fprintf(stdout, "%s: %s for %s\n", did, strings.Join(fs.Args()[1:], ", "), ref)
		if *deploy > 0 {
			fmt.Fprintf(stdout, "deploy #%d is tried again\n", *deploy)
		}
		return nil
	}

	path := ref.path("/scan")
	if *deploy > 0 {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += fmt.Sprintf("%sdeploy=%d", sep, *deploy)
	}
	var v scanView
	if *now {
		if err := c.do(http.MethodPost, ref.path("/scan"), nil, &v); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "looking for known holes in the image of %s\n", ref)
	}
	for {
		if err := c.do(http.MethodGet, path, nil, &v); err != nil {
			return err
		}
		if now == nil || !*now || !v.Scanning {
			break
		}
		time.Sleep(2 * time.Second)
	}
	return printScan(stdout, ref, v, *all)
}

func printScan(w io.Writer, ref svcRef, v scanView, all bool) error {
	switch {
	case v.Scan == nil && !v.Enabled:
		return errors.New("image scanning is off; an admin can turn it on in Settings")
	case v.Scan == nil:
		fmt.Fprintf(w, "The image of %s has not been scanned yet.\n", ref)
		return nil
	}
	s := v.Scan
	if s.Error != "" {
		fmt.Fprintf(w, "The last scan failed: %s\n", s.Error)
	}
	if s.ScannedAt == nil {
		return nil
	}
	fmt.Fprintf(w, "%s, scanned %s\n", s.Image, s.ScannedAt.Local().Format("Jan 02 15:04"))
	n := s.Counts
	fmt.Fprintf(w, "%d critical (%d with a fix), %d high (%d with a fix), %d medium, %d low", n.Critical, n.CriticalFixable, n.High, n.HighFixable, n.Medium, n.Low)
	if n.Unknown > 0 {
		fmt.Fprintf(w, ", %d unrated", n.Unknown)
	}
	if n.Accepted > 0 {
		fmt.Fprintf(w, ", %d accepted", n.Accepted)
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	listed, left := 0, 0
	for _, h := range s.Holes {
		if h.Accepted || !all && !h.Fixable() {
			left++
			continue
		}
		if listed == 0 {
			fmt.Fprintln(tw, "\nHOLE\tSEVERITY\tPACKAGE\tVERSION\tFIXED IN\t")
		}
		listed++
		for i, p := range h.Packages {
			id, severity, note, fixed := h.ID, h.Severity, "", p.FixedIn
			if i > 0 {
				id, severity = "", ""
			} else if h.Attacked {
				note = "used in attacks"
			}
			if fixed == "" {
				fixed = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", id, severity, p.Name, p.Version, fixed, note)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if left > 0 && !all {
		fmt.Fprintf(w, "\n%d more have no fix yet or were accepted; --all lists those without a fix.\n", left)
	}
	return nil
}
