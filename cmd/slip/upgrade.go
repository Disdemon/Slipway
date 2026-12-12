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

const upgradeUsage = `usage:
  slip upgrade                   Versions, and how the last upgrade went
  slip upgrade latest            Upgrade slipd to the latest release, then every server
  slip upgrade vX.Y.Z            Upgrade to that release
  slip upgrade servers           Upgrade the servers whose agent is behind slipd

Upgrading waits until it is over; --no-wait returns once it has started.
If the new slipd is not healthy, the old one and its database are put back.
Servers go one first, then in waves; one that fails goes back to its old agent
and stops the rest.
`

type upgradeServer struct {
	NodeID   string `json:"node_id"`
	Hostname string `json:"hostname"`
	From     string `json:"from"`
	State    string `json:"state"`
	Message  string `json:"message"`
	Wave     int    `json:"wave"`
}

type upgradeStatus struct {
	ID         string          `json:"id"`
	From       string          `json:"from"`
	To         string          `json:"to"`
	StartedBy  string          `json:"started_by"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at"`
	State      string          `json:"state"`
	Step       string          `json:"step"`
	Message    string          `json:"message"`
	Servers    []upgradeServer `json:"servers"`
}

type upgradeInfo struct {
	Version string `json:"version"`
	Latest  *struct {
		Version string `json:"version"`
		URL     string `json:"url"`
	} `json:"latest"`
	Available  bool           `json:"available"`
	CheckError string         `json:"check_error"`
	Blocked    string         `json:"blocked"`
	Status     *upgradeStatus `json:"status"`
	Servers    []struct {
		NodeID    string `json:"node_id"`
		Hostname  string `json:"hostname"`
		Version   string `json:"version"`
		Connected bool   `json:"connected"`
	} `json:"servers"`
}

// upgradeActive matches upgrade.Active.
func upgradeActive(state string) bool {
	switch state {
	case "downloading", "upgrading", "rolling_back", "upgrading_servers":
		return true
	}
	return false
}

func upgradeCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("slip upgrade", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, upgradeUsage) }
	noWait := fs.Bool("no-wait", false, "return once the upgrade has started")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch fs.NArg() {
	case 0:
		return showUpgrade(c, stdout)
	case 1:
	default:
		fs.Usage()
		return errors.New("give one release, latest, or servers")
	}
	var st upgradeStatus
	var err error
	switch arg := fs.Arg(0); arg {
	case "help":
		fmt.Fprint(stdout, upgradeUsage)
		return nil
	case "servers":
		err = c.do(http.MethodPost, "/api/v1/upgrade/servers", nil, &st)
	case "latest":
		err = c.do(http.MethodPost, "/api/v1/upgrade", map[string]string{}, &st)
	default:
		err = c.do(http.MethodPost, "/api/v1/upgrade", map[string]string{"version": arg}, &st)
	}
	if err != nil {
		return err
	}
	if st.From != "" {
		fmt.Fprintf(stdout, "Upgrading slipd from %s to %s.\n", st.From, st.To)
	} else {
		fmt.Fprintf(stdout, "Upgrading the servers to %s.\n", st.To)
	}
	if *noWait {
		fmt.Fprintln(stdout, "Follow it with: slip upgrade")
		return nil
	}
	return followUpgrade(c, st.ID, stdout, time.Second, 45*time.Minute)
}

// followUpgrade prints an upgrade's steps until it is over. slipd stops
// and starts during it, so errors are waited out.
func followUpgrade(c *client, id string, w io.Writer, every, limit time.Duration) error {
	seen := map[string]bool{}
	deadline := time.Now().Add(limit)
	quiet := 0
	for {
		var info upgradeInfo
		err := c.do(http.MethodGet, "/api/v1/upgrade", nil, &info)
		if err != nil {
			quiet++
			if quiet == 3 {
				fmt.Fprintln(w, "slipd is restarting…")
			}
		} else if st := info.Status; st != nil && st.ID == id {
			quiet = 0
			if st.Step != "" && !seen["step:"+st.Step] {
				seen["step:"+st.Step] = true
				fmt.Fprintln(w, st.Step)
			}
			for _, s := range st.Servers {
				key := s.NodeID + ":" + s.State
				if s.State != "waiting" && !seen[key] {
					seen[key] = true
					fmt.Fprintf(w, "  %s: %s%s\n", s.Hostname, words(s.State), colon(s.Message))
				}
			}
			if !upgradeActive(st.State) {
				fmt.Fprintf(w, "The upgrade %s%s\n", outcome(st.State), colon(st.Message))
				if st.State != "done" {
					return errors.New("the upgrade did not finish")
				}
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.New("the upgrade has not finished; follow it with: slip upgrade")
		}
		time.Sleep(every)
	}
}

func outcome(state string) string {
	switch state {
	case "done":
		return "is done."
	case "rolled_back":
		return "was rolled back; the old slipd runs on its database as it was"
	case "servers_stopped":
		return "stopped at a server"
	case "failed":
		return "failed"
	}
	return words(state)
}

func words(s string) string { return strings.ReplaceAll(s, "_", " ") }

func colon(s string) string {
	if s == "" {
		return ""
	}
	return ": " + s
}

func showUpgrade(c *client, w io.Writer) error {
	var info upgradeInfo
	if err := c.do(http.MethodGet, "/api/v1/upgrade", nil, &info); err != nil {
		return err
	}
	fmt.Fprintf(w, "slipd %s", info.Version)
	switch {
	case info.Available && info.Latest != nil:
		fmt.Fprintf(w, "; %s is available (slip upgrade latest)", info.Latest.Version)
	case info.Latest != nil:
		fmt.Fprint(w, "; the latest release")
	}
	fmt.Fprintln(w)
	if info.CheckError != "" {
		fmt.Fprintln(w, "Could not look for a new release:", info.CheckError)
	}
	if info.Blocked != "" {
		fmt.Fprintln(w, "This slipd cannot upgrade itself:", info.Blocked)
	}
	if len(info.Servers) > 0 {
		fmt.Fprintln(w)
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "SERVER\tAGENT\t")
		behind := 0
		for _, s := range info.Servers {
			note := ""
			if !s.Connected {
				note = "offline"
			} else if s.Version != info.Version {
				note = "behind slipd"
				behind++
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Hostname, s.Version, note)
		}
		tw.Flush()
		if behind > 0 {
			fmt.Fprintln(w, "Upgrade them with: slip upgrade servers")
		}
	}
	if st := info.Status; st != nil {
		fmt.Fprintln(w)
		what := "slipd " + st.From + " to " + st.To
		if st.From == "" {
			what = "the servers to " + st.To
		}
		fmt.Fprintf(w, "Last upgrade: %s, started %s by %s: %s%s\n", what, st.StartedAt.Local().Format("2006-01-02 15:04"), st.StartedBy, words(st.State), colon(st.Message))
		if st.Step != "" {
			fmt.Fprintln(w, "  now:", st.Step)
		}
		for _, s := range st.Servers {
			fmt.Fprintf(w, "  %s: %s%s\n", s.Hostname, words(s.State), colon(s.Message))
		}
	}
	return nil
}
