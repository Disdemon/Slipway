package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// Moving apps over from the other platform on a server. See
// docs/adr/0137-moving-an-app-over.md.

type oldGroup struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Services    []struct {
		Name string `json:"name"`
	} `json:"services"`
	Hosts    []string `json:"hosts"`
	Jobs     []string `json:"jobs"`
	Here     bool     `json:"here"`
	Why      string   `json:"why"`
	Warnings []string `json:"warnings"`
	Move     *struct {
		ID       string   `json:"id"`
		Status   string   `json:"status"`
		Step     string   `json:"step"`
		Services []string `json:"services"`
		Hosts    []string `json:"hosts"`
		Notes    []string `json:"notes"`
		Message  string   `json:"message"`
	} `json:"move"`
}

func (g oldGroup) names() []string {
	var out []string
	for _, s := range g.Services {
		out = append(out, s.Name)
	}
	return out
}

// movingApp names an app that moves. Its project and environment may be left out
// when only one has an app of that name.
type movingApp struct{ name, project, env string }

// oldSteps are what a move does, by its name for that.
var oldSteps = map[string]string{
	"check":  "Looking at it here and there",
	"try":    "Copying the data to try it. The old one runs",
	"stop":   "Stopping the old one",
	"copy":   "Copying what was saved since",
	"start":  "Starting it here with that data",
	"switch": "Switching its domains",
	"end":    "It is here. Making sure that the old one stays stopped",
	"back":   "Starting the old one again",
}

func oldGroups(c *client, id string) ([]oldGroup, error) {
	var resp struct {
		Groups []oldGroup `json:"groups"`
	}
	err := c.do(http.MethodGet, "/api/v1/nodes/"+url.PathEscape(id)+"/beside/apps", nil, &resp)
	return resp.Groups, err
}

func printOldGroups(groups []oldGroup, stdout io.Writer) error {
	if len(groups) == 0 {
		fmt.Fprintln(stdout, "Nothing that can move over was recreated here yet. Start on the dashboard's Move in page.")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "APPS\tPROJECT\tSTATE\tDOMAINS")
	for _, g := range groups {
		state, hosts := "not moved yet", g.Hosts
		switch {
		case g.Move != nil && g.Move.Status == "running":
			state = "moving: " + cmp.Or(oldSteps[g.Move.Step], g.Move.Step)
		case g.Move != nil && g.Move.Status == "undoing":
			state = "going back"
		case g.Here:
			state = "here"
			if g.Move != nil {
				hosts = g.Move.Hosts
			}
		case g.Why != "":
			state = "cannot move now: " + g.Why
		case g.Move != nil && g.Move.Status == "failed":
			state = "did not move: " + g.Move.Message
		}
		fmt.Fprintf(tw, "%s\t%s/%s\t%s\t%s\n", strings.Join(g.names(), ", "), g.Project, g.Environment, state, strings.Join(hosts, ", "))
	}
	return tw.Flush()
}

// find is the group of an app, and what the API calls it.
func (a movingApp) find(c *client, id string) (oldGroup, map[string]any, error) {
	groups, err := oldGroups(c, id)
	if err != nil {
		return oldGroup{}, nil, err
	}
	var found []oldGroup
	var where []string
	for _, g := range groups {
		if slices.Contains(g.names(), a.name) && (a.project == "" || a.project == g.Project) && (a.env == "" || a.env == g.Environment) {
			found = append(found, g)
			where = append(where, g.Project+"/"+g.Environment)
		}
	}
	switch len(found) {
	case 0:
		return oldGroup{}, nil, fmt.Errorf("no app %s moved in from the other platform on this server; dok nodes beside --apps %s lists them", a.name, id)
	case 1:
		return found[0], map[string]any{"project": found[0].Project, "environment": found[0].Environment, "service": a.name}, nil
	}
	return oldGroup{}, nil, fmt.Errorf("several have an app %s: %s. Say which one with -p and -e", a.name, strings.Join(where, ", "))
}

func moveOld(c *client, id string, a movingApp, jobs bool, stdout, stderr io.Writer) error {
	g, req, err := a.find(c, id)
	if err != nil {
		return err
	}
	if len(g.Services) > 1 {
		fmt.Fprintf(stderr, "These move together: %s.\n", strings.Join(g.names(), ", "))
	}
	for _, w := range g.Warnings {
		fmt.Fprintln(stderr, w)
	}
	if jobs {
		req["jobs"] = true
	}
	if err := c.do(http.MethodPost, "/api/v1/nodes/"+url.PathEscape(id)+"/beside/apps", req, nil); err != nil {
		return err
	}
	g, err = a.wait(c, id, stderr)
	if err != nil {
		return err
	}
	for _, n := range g.Move.Notes {
		fmt.Fprintln(stderr, n)
	}
	if g.Move.Status != "done" {
		return fmt.Errorf("it did not move over, and the old one runs again. %s", cmp.Or(g.Move.Message, "Somebody stopped it"))
	}
	fmt.Fprintf(stdout, "%s moved over.", strings.Join(g.Move.Services, ", "))
	if len(g.Move.Hosts) > 0 {
		fmt.Fprintf(stdout, " Visitors of %s come here.", strings.Join(g.Move.Hosts, ", "))
	}
	fmt.Fprintf(stdout, " Undo it with --move-back %s.\n", a.name)
	if len(g.Jobs) > 0 {
		fmt.Fprintf(stdout, "These cron jobs are still off: %s.\n", strings.Join(g.Jobs, ", "))
	}
	return nil
}

func backOld(c *client, id string, a movingApp, stdout, stderr io.Writer) error {
	_, req, err := a.find(c, id)
	if err != nil {
		return err
	}
	if err := c.do(http.MethodPost, "/api/v1/nodes/"+url.PathEscape(id)+"/beside/apps/back", req, nil); err != nil {
		return err
	}
	g, err := a.wait(c, id, stderr)
	if err != nil {
		return err
	}
	if g.Move.Status == "done" || g.Move.Message != "" {
		return errors.New(cmp.Or(g.Move.Message, "it was done already; go back again"))
	}
	fmt.Fprintln(stdout, "The old one runs again. What was saved here in the meantime stays here.")
	return nil
}

// wait follows a move until it is over. dokd carries on without it, and may be
// away for a moment.
func (a movingApp) wait(c *client, id string, stderr io.Writer) (oldGroup, error) {
	said, away := "", 0
	for ; ; time.Sleep(besidePoll) {
		g, _, err := a.find(c, id)
		if err != nil {
			if away++; away > 30 {
				return oldGroup{}, fmt.Errorf("the dashboard does not say how it goes (%w); look again with dok nodes beside --apps %s", err, id)
			}
			continue
		}
		away = 0
		if g.Move == nil {
			return oldGroup{}, errors.New("nobody knows how it went")
		}
		switch g.Move.Status {
		case "running", "undoing":
		default:
			return g, nil
		}
		now := cmp.Or(oldSteps[g.Move.Step], g.Move.Step)
		if g.Move.Status == "undoing" {
			now = oldSteps["back"]
		}
		if now != said {
			fmt.Fprintln(stderr, now+"...")
			said = now
		}
	}
}
