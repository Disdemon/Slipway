package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// Sharing a server with another platform. See
// docs/adr/0120-beside-another-platform.md.

const besideUsage = `Usage:
  dok nodes beside <node-id>                Which domains lead to DokForge, and which do not
  dok nodes beside --here HOST <node-id>    Have a domain's visitors come to DokForge
  dok nodes beside --back HOST <node-id>    Have them go to the other platform again
  dok nodes beside --apps <node-id>         What moves over together, and how that went
  dok nodes beside --move APP [-p PROJECT] [-e ENV] [--jobs] <node-id>
                                             Stop the old app, copy its data once more, start it here with
                                             that, and switch its domains, with all that uses the same. If
                                             anything fails the old one runs again. --jobs turns its cron
                                             jobs on
  dok nodes beside --move-back APP [-p PROJECT] [-e ENV] <node-id>
                                             Start the old app again and send its domains there, also while
                                             it moves
  dok nodes beside --take-ports [--yes] <node-id>
                                             DokForge takes ports 80 and 443; the other proxy stops
  dok nodes beside --give-back <node-id>    The other proxy starts again and gets them back
  dok nodes beside --platform <node-id>     All the other platform runs, and what of it is only there
  dok nodes beside --turn-off [--yes] <node-id>
                                             Stop all of it, once DokForge has the ports. Deletes nothing
  dok nodes beside --turn-on <node-id>      Start it again
  dok nodes beside --delete [--data] --yes <node-id>
                                             Delete it, once it is off. Its data stays; with --data what
                                             was copied to DokForge goes too, and the platform's settings

For a server that DokForge shares with Dokploy or Coolify: install it there with
--beside dokploy or --beside coolify.`

type nodeBeside struct {
	Title   string `json:"title"`
	Ports   bool   `json:"ports"`
	Domains []struct {
		Host          string `json:"host"`
		Here          bool   `json:"here"`
		Switched      bool   `json:"switched"`
		NoCertificate bool   `json:"no_certificate"`
	} `json:"domains"`
	Others []string `json:"others"`
	// What else the ports take away.
	LostPaths []string `json:"lost_paths"`
	AlsoLost  []string `json:"also_lost"`
	PlainHTTP []string `json:"plain_http"`
	Message   string   `json:"message"`
	Moving    bool     `json:"moving"`
	Failed    string   `json:"failed"`
}

// besidePoll is how often the server is looked at while its ports change
// hands, and besideWait for how long.
var besidePoll, besideWait = 2 * time.Second, 3 * time.Minute

func nodesBeside(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("nodes beside", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, besideUsage) }
	here := fs.String("here", "", "the domain whose visitors come to DokForge")
	back := fs.String("back", "", "the domain whose visitors go to the other platform again")
	take := fs.Bool("take-ports", false, "take ports 80 and 443")
	give := fs.Bool("give-back", false, "give ports 80 and 443 back")
	apps := fs.Bool("apps", false, "show what moves over together")
	move := fs.String("move", "", "the app to move over, with all that uses the same")
	moveBack := fs.String("move-back", "", "the app to stop moving, or to undo that")
	var project, env string
	fs.StringVar(&project, "p", "", "the app's project, if several have one of that name")
	fs.StringVar(&env, "e", "", "its environment")
	jobs := fs.Bool("jobs", false, "with --move: turn on its cron jobs")
	look := fs.Bool("platform", false, "show all the other platform runs")
	off := fs.Bool("turn-off", false, "stop the other platform")
	on := fs.Bool("turn-on", false, "start it again")
	del := fs.Bool("delete", false, "delete it")
	data := fs.Bool("data", false, "with --delete: its settings, and the data that was copied to DokForge, too")
	yes := fs.Bool("yes", false, "go on although something is only at the other platform")
	if err := fs.Parse(args); err != nil {
		return err
	}
	asked := 0
	for _, on := range []bool{*here != "", *back != "", *apps, *move != "", *moveBack != "", *take, *give, *look, *off, *on, *del} {
		if on {
			asked++
		}
	}
	if fs.NArg() != 1 || asked > 1 || *data && !*del || *jobs && *move == "" || project+env != "" && *move+*moveBack == "" {
		return errors.New(besideUsage)
	}
	id := fs.Arg(0)
	path := "/api/v1/nodes/" + url.PathEscape(id) + "/beside/"
	if host := *here + *back; host != "" {
		if err := c.do(http.MethodPost, path+"domains", map[string]any{"host": host, "here": *here != ""}, nil); err != nil {
			return err
		}
		if *here != "" {
			fmt.Fprintf(stdout, "Visitors of %s come to DokForge within a few seconds. Undo it with --back %s.\n", host, host)
		} else {
			fmt.Fprintf(stdout, "Visitors of %s go to the other platform again within a few seconds.\n", host)
		}
		return nil
	}
	switch {
	case *apps:
		groups, err := oldGroups(c, id)
		if err != nil {
			return err
		}
		return printOldGroups(groups, stdout)
	case *move != "":
		return moveOld(c, id, movingApp{*move, project, env}, *jobs, stdout, stderr)
	case *moveBack != "":
		return backOld(c, id, movingApp{*moveBack, project, env}, stdout, stderr)
	case *look:
		p, err := oldPlatform(c, id)
		if err != nil {
			return err
		}
		return p.print(stdout)
	case *off:
		return turnOff(c, id, *yes, stdout, stderr)
	case *on:
		if err := changePlatform(c, id, map[string]any{"do": "on"}, stderr); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "The other platform runs as before. Its sites answer once it has the ports: --give-back.")
		return nil
	case *del:
		return deletePlatform(c, id, *data, *yes, stdout, stderr)
	}
	if *give {
		if err := changePorts(c, id, false, stderr); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "The other proxy has ports 80 and 443 again.")
		return nil
	}
	b, err := besideOf(c, id)
	if err != nil {
		return err
	}
	if *take {
		if lost := slices.Concat(b.Others, b.LostPaths, b.AlsoLost); len(lost) > 0 && !*yes {
			return fmt.Errorf("only %s has these, and they answer nobody once DokForge has the ports: %s. Move them first, or add --yes",
				b.Title, strings.Join(lost, ", "))
		}
		if len(b.PlainHTTP) > 0 {
			fmt.Fprintf(stderr, "These have no HTTPS at %s, and DokForge sends their visitors on to it: %s. If Cloudflare is in front of them, set its SSL mode to Full, or they go round in circles.\n",
				b.Title, strings.Join(b.PlainHTTP, ", "))
		}
		if err := changePorts(c, id, true, stderr); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "DokForge has ports 80 and 443. %s's proxy is stopped; start it again with --give-back.\n", b.Title)
		return nil
	}
	return besideStatus(b, stdout)
}

// changePorts returns once the ports have changed hands. The dashboard may be
// away for a moment: it is reached through them.
func changePorts(c *client, id string, take bool, stderr io.Writer) error {
	if err := c.do(http.MethodPost, "/api/v1/nodes/"+url.PathEscape(id)+"/beside/ports", map[string]bool{"take": take}, nil); err != nil {
		return err
	}
	fmt.Fprintln(stderr, "The ports are changing hands...")
	var last error
	for end := time.Now().Add(besideWait); time.Now().Before(end); time.Sleep(besidePoll) {
		var b *nodeBeside
		if b, last = besideOf(c, id); last != nil || b.Moving {
			continue
		}
		if b.Failed != "" {
			return errors.New(b.Failed)
		}
		if b.Ports == take {
			return nil
		}
	}
	return fmt.Errorf("the dashboard does not say how it went (%v); look again with dok nodes beside %s", last, id)
}

func besideOf(c *client, id string) (*nodeBeside, error) {
	var resp struct {
		Nodes []struct {
			ID     string      `json:"id"`
			Beside *nodeBeside `json:"beside"`
		} `json:"nodes"`
	}
	if err := c.do(http.MethodGet, "/api/v1/nodes", nil, &resp); err != nil {
		return nil, err
	}
	for _, n := range resp.Nodes {
		if n.ID != id {
			continue
		}
		if n.Beside == nil {
			return nil, errors.New("DokForge does not share this server with another platform")
		}
		return n.Beside, nil
	}
	return nil, fmt.Errorf("no server %s; dok nodes lists them", id)
}

func besideStatus(b *nodeBeside, stdout io.Writer) error {
	if b.Message != "" {
		fmt.Fprintf(stdout, "Visitors do not reach DokForge: %s\n\n", b.Message)
	}
	if b.Ports {
		fmt.Fprintf(stdout, "DokForge has ports 80 and 443, and %s's proxy is stopped.\n", b.Title)
	} else {
		fmt.Fprintf(stdout, "%s has ports 80 and 443, and hands DokForge its visitors.\n", b.Title)
	}
	if len(b.Domains) > 0 {
		fmt.Fprintln(stdout)
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "DOMAIN\tLEADS TO")
		for _, d := range b.Domains {
			to := b.Title
			if d.Here {
				to = "DokForge"
			}
			if d.NoCertificate {
				to += " (no certificate yet)"
			}
			fmt.Fprintf(tw, "%s\t%s\n", d.Host, to)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if len(b.Others) > 0 {
		say := "Only %s has"
		if b.Ports {
			say = "Nobody reaches these, which only %s has"
		}
		fmt.Fprintf(stdout, "\n"+say+": %s\n", b.Title, strings.Join(b.Others, ", "))
	}
	return nil
}
