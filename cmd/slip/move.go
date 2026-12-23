package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"
)

// moveView is a move of a service to another server, as slipd reports it.
type moveView struct {
	Number       int        `json:"number"`
	FromNode     string     `json:"from_node"`
	ToNode       string     `json:"to_node"`
	Status       string     `json:"status"`
	Message      string     `json:"message"`
	Bytes        int64      `json:"bytes"`
	TotalBytes   int64      `json:"total_bytes"`
	Files        int64      `json:"files"`
	StoppedAt    *time.Time `json:"stopped_at"`
	FinishedAt   *time.Time `json:"finished_at"`
	Cleanup      string     `json:"cleanup"`
	Stray        bool       `json:"stray"`
	UseCopy      bool       `json:"use_copy"`
	CleanupError string     `json:"cleanup_error"`
	Forwarding   bool       `json:"forwarding"`
}

func (m moveView) active() bool { return m.FinishedAt == nil }

// leftOn is the server with a copy the move left over.
func (m moveView) leftOn() string {
	if m.Status == "failed" || m.Status == "returning" {
		return m.ToNode
	}
	return m.FromNode
}

// movePoll is how often slip move looks how far a move is.
var movePoll = 2 * time.Second

func moveService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("move", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip move [--project P] [--environment E] [--detach] [--use-copy] NAME SERVER
       slip move [--project P] [--environment E] --cancel [--force] NAME
       slip move [--project P] [--environment E] --clean-up [--force] NAME

Moves a service to another server, given by its host name or ID, with the
files in its volumes. The service is offline while its files are copied; its
domains show a maintenance page. If anything goes wrong, it starts again
where it was, with its files as they were.

Afterwards the old server keeps its copy of the files, and passes visitors
on to the new one. Once the domains' DNS points at the new server, --clean-up
deletes that copy and ends the passing on. While a domain still points at
the old server, while the new one is not connected, or if that copy may be
the only one with what is in it, it does so only with --force.

Such a copy is never replaced either. A service gets one when it went back
from a server it had started on, or when the server it had moved to was
removed. --use-copy starts the service on the copy that SERVER has. The files
the service has now stay behind as a copy of their own.

Interrupting slip move does not stop the move; --cancel does, until the
service starts on the new server. From then on the service only goes back
once the new server has stopped it. If that server broke down and stays off,
--cancel --force takes the service back without it. Changes made on the new
server do not come along. Never let that server run the service again.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	detach := fs.Bool("detach", false, "start the move and do not wait for it")
	cancel := fs.Bool("cancel", false, "stop the move and start the service where it was")
	cleanUp := fs.Bool("clean-up", false, "delete what earlier moves left on other servers")
	useCopy := fs.Bool("use-copy", false, "start it on the copy of its files that server already has, and copy none")
	force := fs.Bool("force", false, "with --clean-up: do it although a domain still points at the old server, the new one is not connected, or the copy may be the only one with what is in it; with --cancel: do not wait for a new server that is off for good")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cancel && *cleanUp {
		return errors.New("use --cancel or --clean-up, not both")
	}
	if *force && !*cancel && !*cleanUp {
		return errors.New("--force only goes with --clean-up or --cancel")
	}
	if *useCopy && (*cancel || *cleanUp) {
		return errors.New("--use-copy only goes with a move")
	}
	want := 2
	if *cancel || *cleanUp {
		want = 1
	}
	if fs.NArg() != want {
		fs.Usage()
		return errors.New("move needs a service name and a server")
	}
	names, err := serverNames(c)
	if err != nil {
		return err
	}
	ref := scope.ref(fs.Arg(0))
	var svc serviceView
	switch {
	case *cancel:
		if err := c.do(http.MethodPost, ref.path("/move/cancel"), map[string]bool{"force": *force}, &svc); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "The move is canceled. %s stays on %s.\n", svc.Name, names(svc.NodeID))
		return nil
	case *cleanUp:
		if err := c.do(http.MethodPost, ref.path("/move/cleanup"), map[string]bool{"force": *force}, &svc); err != nil {
			return err
		}
		for _, m := range svc.Moves {
			if m.Cleanup == "deleting" {
				fmt.Fprintf(stdout, "Deleting the old copy on %s.\n", names(m.leftOn()))
			}
		}
		fmt.Fprintf(stdout, "Only %s answers for %s now.\n", names(svc.NodeID), svc.Name)
		return nil
	}
	if err := c.do(http.MethodPost, ref.path("/move"), map[string]any{"to": fs.Arg(1), "use_copy": *useCopy}, &svc); err != nil {
		return err
	}
	m := svc.newestMove()
	if m == nil {
		return errors.New("slipd did not start a move")
	}
	fmt.Fprintf(stdout, "Moving %s from %s to %s.\n", svc.Name, names(m.FromNode), names(m.ToNode))
	if *detach {
		return nil
	}
	return watchMove(c, ref, m.Number, names, stdout)
}

func (s serviceView) newestMove() *moveView {
	if len(s.Moves) == 0 {
		return nil
	}
	return &s.Moves[len(s.Moves)-1]
}

// serverNames returns what to call a server: its host name, or its ID.
func serverNames(c *client) (func(id string) string, error) {
	var resp struct {
		Nodes []struct {
			ID       string `json:"id"`
			Hostname string `json:"hostname"`
		} `json:"nodes"`
	}
	if err := c.do(http.MethodGet, "/api/v1/nodes", nil, &resp); err != nil {
		return nil, err
	}
	return func(id string) string {
		for _, n := range resp.Nodes {
			if n.ID == id && n.Hostname != "" {
				return n.Hostname
			}
		}
		return id
	}, nil
}

// watchMove says how far a move is until it ends.
func watchMove(c *client, ref svcRef, number int, names func(string) string, stdout io.Writer) error {
	said := ""
	say := func(s string) {
		if s != said {
			fmt.Fprintln(stdout, s)
			said = s
		}
	}
	for {
		var svc serviceView
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		m := svc.newestMove()
		if m == nil || m.Number != number {
			return errors.New("the move is no longer listed")
		}
		switch m.Status {
		case "preparing":
			say(fmt.Sprintf("%s is getting ready. The service still runs.", names(m.ToNode)))
		case "copying":
			if m.UseCopy {
				say(fmt.Sprintf("Stopping it on %s.", names(m.FromNode)))
			} else if m.TotalBytes > 0 {
				// Whole tenths, so that a long copy does not fill the screen.
				say(fmt.Sprintf("Offline. Copying its files: %d%% of %s.", min(m.Bytes*10/m.TotalBytes*10, 100), humanBytes(m.TotalBytes)))
			} else {
				say("Offline. Copying its files.")
			}
		case "starting":
			say(fmt.Sprintf("Starting it on %s.", names(m.ToNode)))
		case "returning":
			say(fmt.Sprintf("It goes back to %s, once %s has stopped it: %s", names(m.FromNode), names(m.ToNode), m.Message))
		case "succeeded":
			offline := ""
			if m.StoppedAt != nil && m.FinishedAt != nil {
				offline = fmt.Sprintf(" It was offline for %s.", m.FinishedAt.Sub(*m.StoppedAt).Round(time.Second))
			}
			fmt.Fprintf(stdout, "%s runs on %s.%s\n", svc.Name, names(m.ToNode), offline)
			if m.Forwarding {
				fmt.Fprintf(stdout, "%s passes visitors on until you point the DNS of its domains at %s.\n", names(m.FromNode), names(m.ToNode))
			}
			if m.Cleanup != "" && m.Stray {
				fmt.Fprintf(stdout, "%s still has the files it used before. Delete them only if you do not need them, with: slip move --clean-up --force %s\n", names(m.FromNode), svc.Name)
			} else if m.Cleanup != "" {
				fmt.Fprintf(stdout, "%s still has the old copy of its files. When all is well, delete it with: slip move --clean-up %s\n", names(m.FromNode), svc.Name)
			}
			return nil
		default:
			kept := ""
			if m.Cleanup == "kept" {
				kept = fmt.Sprintf("\n%s keeps its copy of the files, with anything written there. Delete it with: slip move --clean-up --force %s", names(m.ToNode), svc.Name)
			}
			return fmt.Errorf("the move failed: %s\n%s is on %s, with its files as they were%s", m.Message, svc.Name, names(svc.NodeID), kept)
		}
		time.Sleep(movePoll)
	}
}
