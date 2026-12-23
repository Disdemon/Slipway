package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Copying changes between environments. See
// docs/adr/0066-copying-changes.md.

type comparison struct {
	From     string       `json:"from"`
	To       string       `json:"to"`
	Revision string       `json:"revision"`
	Services []difference `json:"services"`
}

type difference struct {
	Name    string       `json:"name"`
	Shared  bool         `json:"shared"`
	Status  string       `json:"status"`
	Changes []heldChange `json:"changes"`
	Secrets []string     `json:"secrets"`
	Notes   []string     `json:"notes"`
}

type copyPick struct {
	Service string `json:"service,omitempty"`
	Shared  bool   `json:"shared,omitempty"`
	Change  string `json:"change"`
}

func copyChangesCommand(c *client, action string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("changes "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip changes compare --from ENV [--project P] [--environment E]
       slip changes copy --from ENV [--project P] [--environment E] [--wait] SERVICE[/CHANGE]...

compare shows what one environment has that another, production by default,
does not. copy copies some of it there and deploys it: a service that is new
there, everything that differs in one but what only the target has, or one
change by the name compare gives it, as in web/variable:LOG_LEVEL. Shared
variables go by the name shared.

Values of secrets are never copied, and compare says which are missing.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	from := fs.String("from", "", "environment to compare with or copy from")
	var wait *bool
	if action == "copy" {
		wait = fs.Bool("wait", false, "leave the changes waiting for review, if the environment has changes reviewed; new services start all the same")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" || (action == "compare") != (fs.NArg() == 0) {
		fs.Usage()
		return fmt.Errorf("changes %s needs --from%s", action, map[string]string{"copy": " and what to copy"}[action])
	}
	ref := scope.ref("")
	path := func(end string, q url.Values) string {
		if ref.env != "" {
			q.Set("environment", ref.env)
		}
		p := "/api/v1/projects/" + url.PathEscape(ref.project) + "/changes" + end
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		return p
	}
	var cmp comparison
	if err := c.do(http.MethodGet, path("/compare", url.Values{"from": {*from}}), nil, &cmp); err != nil {
		return err
	}
	if action == "compare" {
		printComparison(stdout, cmp)
		return nil
	}

	req := struct {
		From     string     `json:"from"`
		Revision string     `json:"revision"`
		Changes  []copyPick `json:"changes,omitempty"`
		New      []string   `json:"new,omitempty"`
	}{From: *from, Revision: cmp.Revision}
	for _, arg := range fs.Args() {
		name, change, one := strings.Cut(arg, "/")
		var d *difference
		for i := range cmp.Services {
			if cmp.Services[i].Name == name && cmp.Services[i].Status != "extra" {
				d = &cmp.Services[i]
			}
		}
		if d == nil {
			return fmt.Errorf("%s has nothing to copy from %s", name, cmp.From)
		}
		if d.Status == "new" {
			if one {
				return fmt.Errorf("%s is new in %s: copy it whole", name, cmp.To)
			}
			req.New = append(req.New, name)
			continue
		}
		picked := 0
		for _, ch := range d.Changes {
			if one && ch.ID == change || !one && ch.Action != "remove" {
				pick := copyPick{Service: d.Name, Change: ch.ID}
				if d.Shared {
					pick = copyPick{Shared: true, Change: ch.ID}
				}
				req.Changes = append(req.Changes, pick)
				picked++
			}
		}
		if picked == 0 {
			return fmt.Errorf("%s has nothing to copy; see: slip changes compare", arg)
		}
	}
	q := url.Values{}
	if *wait {
		q.Set("review", "auto")
	}
	var out struct {
		Count    int      `json:"count"`
		Waiting  bool     `json:"waiting"`
		New      []string `json:"new"`
		Building []string `json:"building"`
		Notes    []string `json:"notes"`
	}
	if err := c.do(http.MethodPost, path("/copy", q), req, &out); err != nil {
		return err
	}
	if out.Count > 0 {
		what := "deployed"
		if out.Waiting {
			what = "waiting for review; deploy with: slip changes deploy"
		}
		fmt.Fprintf(stdout, "%s copied to %s, %s.\n", count(out.Count, "change"), cmp.To, what)
	}
	if len(out.New) > 0 {
		fmt.Fprintf(stdout, "Made in %s: %s.\n", cmp.To, strings.Join(out.New, ", "))
	}
	if len(out.Building) > 0 {
		fmt.Fprintf(stdout, "Building %s.\n", strings.Join(out.Building, ", "))
	}
	for _, n := range out.Notes {
		fmt.Fprintf(stdout, "Note: %s\n", n)
	}
	return nil
}

func printComparison(w io.Writer, c comparison) {
	if len(c.Services) == 0 {
		fmt.Fprintf(w, "%s has everything %s has.\n", c.To, c.From)
		return
	}
	for _, d := range c.Services {
		switch d.Status {
		case "new":
			fmt.Fprintf(w, "%s (new in %s)\n", d.Name, c.To)
		case "extra":
			fmt.Fprintf(w, "%s (only in %s)\n", d.Name, c.To)
		default:
			fmt.Fprintln(w, d.Name)
		}
		for _, ch := range d.Changes {
			fmt.Fprintf(w, "  %s  (%s)\n", changeLine(ch), ch.ID)
		}
		for _, k := range d.Secrets {
			fmt.Fprintf(w, "  ! %s is a secret %s has no value for\n", k, c.To)
		}
		for _, n := range d.Notes {
			fmt.Fprintf(w, "  %s\n", n)
		}
	}
}
