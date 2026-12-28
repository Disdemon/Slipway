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

// A second copy of a Postgres database on another server; see
// docs/adr/0109-database-failover.md.

type failoverView struct {
	Stage   string `json:"stage"`
	Message string `json:"message"`
}

type failoverStatus struct {
	Protected bool         `json:"protected"`
	Waiting   string       `json:"waiting"`
	Copies    []copyStatus `json:"copies"`
	Keepers   []copyStatus `json:"keepers"`
}

type copyStatus struct {
	NodeID      string `json:"node_id"`
	State       string `json:"state"`
	Message     string `json:"message"`
	BehindBytes int64  `json:"behind_bytes"`
}

func failoverCommand(c *client, args []string, stdout, stderr io.Writer) error {
	do := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		do, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("failover", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip failover on [--second SERVER] [--third SERVER] [--detach] NAME
       slip failover off|status|switch NAME
       slip failover replace [--lost SERVER] [--to SERVER] NAME

Keeps a second copy of a Postgres database on another server. When the server
of the main copy is lost, the other one takes over by itself, usually within
a minute, and apps reach it under the same name.

It takes three connected servers: two with a copy, and a third that only
votes on which copy is the main one. Slipway chooses the ones you leave out.
The database starts again once when this is turned on or off.

What an app saved is on both servers before the database says so. Saving
therefore takes a little longer, by the time a message takes to the other
server and back.

switch makes the second copy the main one now, such as before you restart its
server. replace gives the part of a lost server to another one; leave --lost
out for a server that you removed from Slipway.

Each takes --project and --environment. Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	var second, third, lost, to *string
	detach := new(bool)
	switch do {
	case "on":
		second = fs.String("second", "", "server for the second copy, by host name or ID")
		third = fs.String("third", "", "server that only votes")
		detach = fs.Bool("detach", false, "do not wait until the second copy is there")
	case "replace":
		lost = fs.String("lost", "", "server whose part another one takes")
		to = fs.String("to", "", "server that takes it")
	case "off", "status", "switch":
	default:
		fs.Usage()
		return errors.New("failover needs on, off, status, switch or replace")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("failover needs the name of one database")
	}
	names, err := serverNames(c)
	if err != nil {
		return err
	}
	ref := scope.ref(fs.Arg(0))
	var svc serviceView
	switch do {
	case "on":
		if err := c.do(http.MethodPut, ref.path("/failover"), map[string]string{"second": *second, "third": *third}, &svc); err != nil {
			return err
		}
		if *detach {
			fmt.Fprintf(stdout, "%s gets a second copy. See how far it is with: slip failover status %s\n", svc.Name, svc.Name)
			return nil
		}
		return watchFailover(c, ref, stdout, names)
	case "off":
		if err := c.do(http.MethodDelete, ref.path("/failover"), nil, &svc); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s goes back to one copy, on %s.\n", svc.Name, names(svc.NodeID))
		return nil
	case "switch":
		if err := c.do(http.MethodPost, ref.path("/failover/switch"), nil, &svc); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "The second copy is the main one now. Apps connect to it again by themselves.")
		return nil
	case "replace":
		if err := c.do(http.MethodPost, ref.path("/failover/replace"), map[string]string{"lost": *lost, "to": *to}, &svc); err != nil {
			return err
		}
	default:
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
	}
	printFailover(stdout, svc, names)
	return nil
}

// failoverPoll is how often slip failover on looks how far it is.
var failoverPoll = 2 * time.Second

func watchFailover(c *client, ref svcRef, stdout io.Writer, names func(string) string) error {
	said := ""
	for {
		var svc serviceView
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		if svc.Failover == nil {
			return errors.New("the second copy was turned off")
		}
		if svc.Failover.Stage == "off" || svc.Failover.Stage == "leaving" {
			if svc.Failover.Message == "" {
				return errors.New("the second copy was turned off")
			}
			return errors.New("the database runs alone as before: " + svc.Failover.Message)
		}
		if svc.Failover.Stage == "on" {
			printFailover(stdout, svc, names)
			return nil
		}
		if s := failoverSays[svc.Failover.Stage]; s != said {
			fmt.Fprintln(stdout, s)
			said = s
		}
		time.Sleep(failoverPoll)
	}
}

var failoverSays = map[string]string{
	"preparing": "The servers get ready. The database runs as before.",
	"switching": "The database starts again as the main copy.",
	"copying":   "The database runs. Its data is copied to the other server.",
	"leaving":   "The second copy is being removed.",
}

func printFailover(w io.Writer, svc serviceView, names func(string) string) {
	st := svc.FailoverStatus
	if svc.Failover == nil || st == nil {
		fmt.Fprintf(w, "%s has one copy, on %s.\n", svc.Name, names(svc.NodeID))
		if svc.Failover != nil && svc.Failover.Message != "" {
			fmt.Fprintf(w, "The last try to give it a second one failed: %s\n", svc.Failover.Message)
		}
		return
	}
	switch {
	case st.Protected:
		fmt.Fprintf(w, "%s survives the loss of a server.\n", svc.Name)
	case failoverSays[svc.Failover.Stage] != "":
		fmt.Fprintln(w, failoverSays[svc.Failover.Stage])
	default:
		fmt.Fprintf(w, "%s would NOT survive the loss of a server now.\n", svc.Name)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	line := func(what string, s copyStatus) {
		server := "a removed server"
		if s.NodeID != "" {
			server = names(s.NodeID)
		}
		state := strings.ReplaceAll(s.State, "_", " ")
		if s.BehindBytes > 0 {
			state += ", about " + humanBytes(s.BehindBytes) + " behind"
		}
		if s.Message != "" {
			state += ": " + s.Message
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", what, server, state)
	}
	for _, s := range st.Copies {
		line("copy", s)
	}
	for _, s := range st.Keepers {
		line("vote", s)
	}
	_ = tw.Flush()
}
