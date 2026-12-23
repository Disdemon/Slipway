package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"
)

// Updates of a server's operating system: see docs/adr/0075-server-updates.md.

type nodeSystem struct {
	Name            string `json:"name"`
	Kernel          string `json:"kernel"`
	Unsupported     string `json:"unsupported"`
	CheckError      string `json:"check_error"`
	Security        int    `json:"security"`
	Docker          int    `json:"docker"`
	RestartRequired bool   `json:"restart_required"`
	ControlPlane    bool   `json:"control_plane"`
	Installing      bool   `json:"installing"`
	Packages        []struct {
		Name     string `json:"name"`
		From     string `json:"from"`
		To       string `json:"to"`
		Security bool   `json:"security"`
		Docker   bool   `json:"docker"`
	} `json:"packages"`
	Install *struct {
		Count  int    `json:"count"`
		Error  string `json:"error"`
		Output string `json:"output"`
	} `json:"install"`
}

// nodesUpdates is `slip nodes updates [--install] <id>`: it looks for updates and lists
// them, or installs them and waits.
func nodesUpdates(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("nodes updates", flag.ContinueOnError)
	fs.SetOutput(stderr)
	install := fs.Bool("install", false, "install them, and wait until that is done")
	security := fs.Bool("security", false, "with --install, only those that fix security holes")
	docker := fs.Bool("docker", false, "with --install, also Docker's own, which restart every app on the server")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: slip nodes updates [--install] [--security] [--docker] <server-id>")
	}
	if !*install && (*security || *docker) {
		return errors.New("--security and --docker go with --install")
	}
	id := fs.Arg(0)
	path := "/api/v1/nodes/" + url.PathEscape(id)
	long := *c
	long.http = &http.Client{Timeout: 6 * time.Minute, Transport: c.http.Transport}
	var sys nodeSystem
	if err := long.do(http.MethodPost, path+"/updates/check", nil, &sys); err != nil {
		return err
	}
	if !*install {
		printUpdates(stdout, id, sys)
		return nil
	}
	if err := c.do(http.MethodPost, path+"/updates/install", map[string]bool{"security_only": *security, "docker": *docker}, &sys); err != nil {
		return err
	}
	if sys.Install != nil {
		fmt.Fprintf(stdout, "Installing %d on %s.\n", sys.Install.Count, id)
	}
	var lost time.Time // since when slipd does not answer
	for {
		time.Sleep(3 * time.Second)
		var now nodeSystem
		if err := c.do(http.MethodGet, path+"/system", nil, &now); err != nil {
			// On the control plane's own server, slipd may be away for a moment.
			if lost.IsZero() {
				lost = time.Now()
			}
			if time.Since(lost) > 5*time.Minute {
				return err
			}
			continue
		}
		lost = time.Time{}
		if now.Installing {
			continue
		}
		if now.Install != nil && now.Install.Error != "" {
			fmt.Fprintln(stdout, now.Install.Output)
			return errors.New(now.Install.Error)
		}
		fmt.Fprintln(stdout, "Installed.")
		if now.RestartRequired {
			fmt.Fprintf(stdout, "Some of it works only after a restart: slip nodes restart %s\n", id)
		}
		return nil
	}
}

func printUpdates(stdout io.Writer, id string, sys nodeSystem) {
	fmt.Fprintf(stdout, "%s runs %s, kernel %s.\n", id, sys.Name, sys.Kernel)
	if sys.RestartRequired {
		fmt.Fprintf(stdout, "It needs a restart: slip nodes restart %s\n", id)
	}
	if len(sys.Packages) == 0 {
		fmt.Fprintln(stdout, "It is up to date.")
		return
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PACKAGE\tFROM\tTO\tNOTE")
	for _, p := range sys.Packages {
		note := ""
		switch {
		case p.Docker:
			note = "restarts every app"
		case p.Security:
			note = "security"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.Name, p.From, p.To, note)
	}
	_ = tw.Flush()
	fmt.Fprintf(stdout, "Install them with: slip nodes updates --install %s\n", id)
}

// nodesRestart is `slip nodes restart <id>`.
func nodesRestart(c *client, id string, stdout io.Writer) error {
	if err := c.do(http.MethodPost, "/api/v1/nodes/"+url.PathEscape(id)+"/restart", nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s restarts now. Its apps come back with it.\n", id)
	return nil
}
