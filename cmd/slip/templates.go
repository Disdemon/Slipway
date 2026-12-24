package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
)

// Templates. See docs/adr/0021-templates.md, and for community templates,
// named catalogue/template, docs/adr/0038-community-templates.md.

type templateInput struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Hint     string `json:"hint"`
	Kind     string `json:"kind"`
	Default  string `json:"default"`
	Optional bool   `json:"optional"`
}

type templateView struct {
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Category    string          `json:"category"`
	Website     string          `json:"website"`
	Inputs      []templateInput `json:"inputs"`
	Services    []string        `json:"services"`
	Databases   []string        `json:"databases"`
	Images      []string        `json:"images"`
	Volumes     []string        `json:"volumes"`
	Ports       []string        `json:"ports"`
	File        string          `json:"file"`
	Tier        string          `json:"tier"`
	Catalogue   string          `json:"catalogue"`
	Source      string          `json:"source"`
	// Tried is what starting it on a test server gave, if somebody did.
	Tried *struct {
		At  string `json:"at"`
		OK  bool   `json:"ok"`
		Why string `json:"why"`
	} `json:"tried"`
}

// ref is how slip names the template: catalogue/name for a community one.
func (t templateView) ref() string {
	if t.Catalogue != "" {
		return t.Catalogue + "/" + t.Name
	}
	return t.Name
}

// templatePath is the API path of a template slip names name or
// catalogue/name, with its query.
func templatePath(prefix, ref string) string {
	catalogue, name, ok := strings.Cut(ref, "/")
	if !ok {
		return prefix + "/templates/" + url.PathEscape(ref)
	}
	return prefix + "/templates/" + url.PathEscape(name) + "?catalogue=" + url.QueryEscape(catalogue)
}

// printUntested says what a community template runs.
func printUntested(w io.Writer, t templateView) {
	switch {
	case t.Tried == nil:
		fmt.Fprintf(w, "Untested community template, from the %s catalogue: Slipway has not deployed or checked it.\n", t.Catalogue)
	case t.Tried.OK:
		fmt.Fprintf(w, "Community template, from the %s catalogue: it started on a test server on %s, and nobody tried more than that.\n", t.Catalogue, t.Tried.At)
	default:
		fmt.Fprintf(w, "Community template, from the %s catalogue: it did not start on a test server on %s: %s\n", t.Catalogue, t.Tried.At, cmpOr(t.Tried.Why, "no reason given"))
	}
	if t.Source != "" {
		fmt.Fprintln(w, t.Source)
	}
	fmt.Fprintf(w, "  Images:  %s\n", strings.Join(t.Images, ", "))
	fmt.Fprintf(w, "  Volumes: %s\n", cmpOr(strings.Join(t.Volumes, ", "), "none"))
	fmt.Fprintf(w, "  Domains route to: %s\n", cmpOr(strings.Join(t.Ports, ", "), "none"))
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

const templatesUsage = `Usage: slip templates [ls] [--verified|--community]
       slip templates show <template>
       slip templates deploy [--project P] [--environment E] [--name N] --domain D [--set KEY=VALUE]... [--untested] <template>
       slip templates update [--project P] [--environment E] [--set KEY=VALUE]... [--yes] <name>
       slip templates save [--project P] [--environment E] --title T [--name N] [--description D] [--category C]
                           [--ask|--new|--keep SERVICE.KEY]... [--yes]
       slip templates rm own/<name>
       slip templates catalogues [ls]
       slip templates catalogues add [--title T] [--token TOKEN] <name> <https://.../index.json>
       slip templates catalogues on|off|rm|refresh <name>

Templates deploy an app, with its databases, in one step. Verified ones are
built in, and each is a slipway.toml tested by CI every week. Community
ones, named catalogue/template, come from template catalogues Slipway
fetches every hour, and are not tested: slip templates show lists what one
runs, and deploying one takes --untested.

--domain is where the app answers; --set gives a template's other inputs,
which slip templates show lists. Passwords and keys it generates for you
are printed once, when it is deployed: keep them.

slip templates update shows what the newer version of an app's template
changes, and makes the changes with --yes. The name is its stack's. What you
changed yourself stays as it is.

slip templates save makes a template of your own from an environment, named
own/N. Without --yes it only shows what it would ask for, make anew and keep.
A secret's value is never part of it: --new makes one each time, --ask asks.

Catalogues are managed by admins: Slipway's own can be turned off; others
are added by URL, with a bearer token for a private one.
`

func templatesCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "ls":
		return listTemplates(c, args, stdout, stderr)
	case "catalogues", "catalogue":
		return cataloguesCommand(c, args, stdout, stderr)
	case "show":
		if len(args) != 1 {
			return errors.New("usage: slip templates show <template>")
		}
		var t templateView
		if err := c.do(http.MethodGet, templatePath("/api/v1", args[0]), nil, &t); err != nil {
			return err
		}
		if t.Tier == "community" {
			printUntested(stdout, t)
			fmt.Fprintln(stdout)
		}
		fmt.Fprintf(stdout, "%s: %s\n%s\n\nServices: %s\n", t.Title, t.Description, t.Website, strings.Join(t.Services, ", "))
		if len(t.Databases) > 0 {
			fmt.Fprintf(stdout, "Databases: %s\n", strings.Join(t.Databases, ", "))
		}
		fmt.Fprintln(stdout, "\nInputs:")
		for _, in := range t.Inputs {
			flagName := "--set " + in.Key + "=..."
			if in.Key == "domain" {
				flagName = "--domain ..."
			}
			req := ""
			if in.Optional {
				req = " (optional)"
			}
			fmt.Fprintf(stdout, "  %-28s %s%s\n", flagName, in.Label, req)
			if in.Hint != "" {
				fmt.Fprintf(stdout, "  %-28s %s\n", "", in.Hint)
			}
		}
		fmt.Fprintf(stdout, "\n%s:\n\n%s", "slipway.toml", t.File)
		return nil
	case "deploy":
		return deployTemplate(c, args, stdout, stderr)
	case "save":
		return saveTemplate(c, args, stdout, stderr)
	case "rm":
		if len(args) != 1 || !strings.HasPrefix(args[0], "own/") {
			return errors.New("usage: slip templates rm own/<name>")
		}
		name := strings.TrimPrefix(args[0], "own/")
		if err := c.do(http.MethodDelete, "/api/v1/own-templates/"+url.PathEscape(name), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed %s. Apps deployed from it stay as they are.\n", args[0])
		return nil
	case "update":
		return updateApp(c, args, stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, templatesUsage)
		return nil
	default:
		fmt.Fprint(stderr, templatesUsage)
		return fmt.Errorf("unknown templates command %q", sub)
	}
}

func listTemplates(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("templates ls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	verified := fs.Bool("verified", false, "list only the verified templates")
	community := fs.Bool("community", false, "list only the community templates")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var resp struct {
		Templates []templateView `json:"templates"`
	}
	if err := c.do(http.MethodGet, "/api/v1/templates", nil, &resp); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TEMPLATE\tTIER\tCATEGORY\tDESCRIPTION")
	for _, t := range resp.Templates {
		isCommunity := t.Tier == "community"
		if (*verified && t.Tier != "verified") || (*community && !isCommunity) {
			continue
		}
		tier := "verified"
		switch {
		case t.Tier == "own":
			tier = "yours"
		case isCommunity && t.Tried == nil:
			tier = "untested"
		case isCommunity && t.Tried.OK:
			tier = "starts"
		case isCommunity:
			tier = "did not start"
		}
		desc := t.Description
		if len(desc) > 80 {
			desc = desc[:77] + "..."
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.ref(), tier, t.Category, desc)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "\nDeploy one with: slip templates deploy --project P --domain app.example.com <template>")
	return nil
}

// setFlags collects repeated --set KEY=VALUE flags.
type setFlags map[string]string

func (s setFlags) String() string { return "" }

func (s setFlags) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("%q is not KEY=VALUE", v)
	}
	s[k] = val
	return nil
}

func deployTemplate(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("templates deploy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, templatesUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	name := fs.String("name", "", "the stack's name (default: the template's)")
	domain := fs.String("domain", "", "the domain the app answers at")
	inputs := setFlags{}
	fs.Var(inputs, "set", "another input, KEY=VALUE; repeat for each")
	untested := fs.Bool("untested", false, "deploy a community template, which Slipway has not tested")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: slip templates deploy [--project P] --domain D [--set KEY=VALUE]... <template>")
	}
	if *domain != "" {
		inputs["domain"] = *domain
	}
	if strings.Contains(fs.Arg(0), "/") && !strings.HasPrefix(fs.Arg(0), "own/") {
		var t templateView
		if err := c.do(http.MethodGet, templatePath("/api/v1", fs.Arg(0)), nil, &t); err != nil {
			return err
		}
		printUntested(stderr, t)
		if !*untested {
			return errors.New("look at what it runs (slip templates show " + fs.Arg(0) + "), then deploy it with --untested")
		}
	}
	ref := scope.ref(fs.Arg(0))
	body := map[string]any{"inputs": map[string]string(inputs)}
	if !ref.production() {
		body["environment"] = ref.env
	}
	if *name != "" {
		body["stack"] = *name
	}
	var out struct {
		Stack       stackView `json:"stack"`
		Notes       string    `json:"notes"`
		Credentials []struct {
			Service string `json:"service"`
			Key     string `json:"key"`
			Value   string `json:"value"`
		} `json:"credentials"`
	}
	if err := c.do(http.MethodPost, templatePath(projectPath(ref.project), fs.Arg(0)), body, &out); err != nil {
		return err
	}
	printStack(stdout, out.Stack, true)
	if len(out.Credentials) > 0 {
		fmt.Fprintln(stdout, "\nGenerated for you, shown this once; keep them somewhere safe:")
		for _, cr := range out.Credentials {
			fmt.Fprintf(stdout, "  %s %s=%s\n", cr.Service, cr.Key, cr.Value)
		}
	}
	if out.Notes != "" {
		fmt.Fprintf(stdout, "\n%s\n", out.Notes)
	}
	return nil
}

// choiceFlag collects the variables to do one thing with.
type choiceFlag struct {
	choices map[string]string
	choice  string
}

func (f choiceFlag) String() string { return "" }

func (f choiceFlag) Set(v string) error {
	if svc, k, ok := strings.Cut(v, "."); !ok || svc == "" || k == "" {
		return fmt.Errorf("%q is not SERVICE.KEY", v)
	}
	f.choices[v] = f.choice
	return nil
}

// saveTemplate makes a template of one's own from an environment. See
// docs/adr/0084-own-templates.md.
func saveTemplate(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("templates save", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, templatesUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	title := fs.String("title", "", "the template's title")
	name := fs.String("name", "", "its name (default: the project's, or the one it was saved with before)")
	description := fs.String("description", "", "what it is for")
	category := fs.String("category", "", "its category in the marketplace")
	yes := fs.Bool("yes", false, "save it, rather than only show what it would have")
	choices := map[string]string{}
	fs.Var(choiceFlag{choices, "ask"}, "ask", "ask for this variable or secret each time, SERVICE.KEY; repeat for each")
	fs.Var(choiceFlag{choices, "new"}, "new", "make this secret anew each time, SERVICE.KEY; repeat for each")
	fs.Var(choiceFlag{choices, "keep"}, "keep", "keep this variable's value, SERVICE.KEY; repeat for each")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: slip templates save [--project P] --title T [--ask|--new|--keep SERVICE.KEY]... [--yes]")
	}
	ref := scope.ref("template")
	path := projectPath(ref.project) + "/template"
	if !ref.production() {
		path += "?environment=" + url.QueryEscape(ref.env)
	}
	var d struct {
		Name        string   `json:"name"`
		Title       string   `json:"title"`
		Description string   `json:"description"`
		Category    string   `json:"category"`
		Services    []string `json:"services"`
		Domains     []string `json:"domains"`
		Notes       []string `json:"notes"`
		Values      []struct {
			Service string `json:"service"`
			Key     string `json:"key"`
			Secret  bool   `json:"secret"`
			Choice  string `json:"choice"`
		} `json:"values"`
	}
	if err := c.do(http.MethodGet, path, nil, &d); err != nil {
		return err
	}
	req := map[string]any{"name": cmp.Or(*name, d.Name), "title": cmp.Or(*title, d.Title), "description": cmp.Or(*description, d.Description),
		"category": cmp.Or(*category, d.Category)}
	fmt.Fprintf(stdout, "own/%s: %s\nServices: %s\n", req["name"], req["title"], strings.Join(d.Services, ", "))
	if len(d.Domains) > 0 {
		fmt.Fprintf(stdout, "Asks for a domain in place of: %s\n", strings.Join(d.Domains, ", "))
	}
	all := map[string]string{}
	for _, v := range d.Values {
		all[v.Service+"."+v.Key] = v.Choice
	}
	for id, choice := range choices {
		if _, ok := all[id]; !ok {
			return fmt.Errorf("there is no variable %s", id)
		}
		all[id] = choice
	}
	for _, x := range []struct{ choice, title string }{{"ask", "Asks for"}, {"new", "Makes anew"}, {"keep", "Keeps the value of"}} {
		var ids []string
		for id, choice := range all {
			if choice == x.choice {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			slices.Sort(ids)
			fmt.Fprintf(stdout, "%s: %s\n", x.title, strings.Join(ids, ", "))
		}
	}
	for i, n := range d.Notes {
		if i == 0 {
			fmt.Fprintln(stdout, "Not part of it:")
		}
		fmt.Fprintf(stdout, "  - %s\n", n)
	}
	if !*yes {
		fmt.Fprintln(stdout, "\nNothing was saved. Everybody who signs in here can read what it keeps. If that is fine, add --yes.")
		return nil
	}
	req["choices"] = all
	if err := c.do(http.MethodPost, path, req, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nSaved. Deploy it with: slip templates deploy --project P own/%s\n", req["name"])
	return nil
}

// updateApp shows what the newer version of an app's template changes, and
// with --yes makes the changes. See docs/adr/0083-app-updates.md.
func updateApp(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("templates update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, templatesUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	inputs := setFlags{}
	fs.Var(inputs, "set", "an input the new version asks for, KEY=VALUE; repeat for each")
	yes := fs.Bool("yes", false, "make the changes, rather than only show them")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: slip templates update [--project P] [--set KEY=VALUE]... [--yes] <name>")
	}
	ref := scope.ref(fs.Arg(0))
	var st stackView
	if err := c.do(http.MethodGet, stackPath(ref, ""), nil, &st); err != nil {
		return err
	}
	if !st.Update {
		fmt.Fprintf(stdout, "%s has no update.\n", ref)
		return nil
	}
	var u struct {
		Title    string          `json:"title"`
		Revision string          `json:"revision"`
		Asks     []templateInput `json:"asks"`
		Notes    []string        `json:"notes"`
		Services []struct {
			Name    string       `json:"name"`
			New     bool         `json:"new"`
			Runs    string       `json:"runs"`
			Changes []heldChange `json:"changes"`
			Kept    []heldChange `json:"kept"`
		} `json:"services"`
	}
	if err := c.do(http.MethodGet, stackPath(ref, "/update"), nil, &u); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Update of %s (%s):\n", ref, u.Title)
	for _, s := range u.Services {
		switch {
		case s.New:
			fmt.Fprintf(stdout, "\n%s, new, runs %s\n", s.Name, s.Runs)
		case len(s.Changes) > 0:
			fmt.Fprintf(stdout, "\n%s\n", s.Name)
		}
		for _, ch := range s.Changes {
			fmt.Fprintf(stdout, "  %s\n", changeLine(ch))
		}
	}
	kept := false
	for _, s := range u.Services {
		for _, ch := range s.Kept {
			if !kept {
				fmt.Fprintln(stdout, "\nYou changed these yourself, so they stay:")
				kept = true
			}
			fmt.Fprintf(stdout, "  %s of %s\n", ch.Name, s.Name)
		}
	}
	if len(u.Notes) > 0 {
		fmt.Fprintln(stdout, "\nLeft to you:")
		for _, n := range u.Notes {
			fmt.Fprintf(stdout, "  - %s\n", n)
		}
	}
	for _, in := range u.Asks {
		if inputs[in.Key] == "" {
			fmt.Fprintf(stdout, "\nThe new version needs --set %s=... (%s)\n", in.Key, in.Label)
		}
	}
	if !*yes {
		fmt.Fprintln(stdout, "\nNothing was changed. The app may change its data when the new version starts, and going\nback does not undo that: take a backup first if the data matters. Then add --yes.")
		return nil
	}
	if err := c.do(http.MethodPost, stackPath(ref, "/update"), map[string]any{"revision": u.Revision, "inputs": map[string]string(inputs)}, &st); err != nil {
		return err
	}
	fmt.Fprintln(stdout)
	printStack(stdout, st, true)
	return nil
}

type catalogueView struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	URL       string   `json:"url"`
	TokenSet  bool     `json:"token_set"`
	Enabled   bool     `json:"enabled"`
	Builtin   bool     `json:"builtin"`
	FetchedAt string   `json:"fetched_at"`
	Error     string   `json:"error"`
	Templates int      `json:"templates"`
	Skipped   []string `json:"skipped"`
}

func cataloguesCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	path := func(id string) string { return "/api/v1/template-catalogues/" + url.PathEscape(id) }
	one := func() (string, error) {
		if len(args) != 1 {
			return "", fmt.Errorf("usage: slip templates catalogues %s <name>", sub)
		}
		return args[0], nil
	}
	var resp struct {
		Catalogues []catalogueView `json:"catalogues"`
	}
	switch sub {
	case "ls":
		if err := c.do(http.MethodGet, "/api/v1/template-catalogues", nil, &resp); err != nil {
			return err
		}
	case "add":
		fs := flag.NewFlagSet("templates catalogues add", flag.ContinueOnError)
		fs.SetOutput(stderr)
		title := fs.String("title", "", "its title (default: its name)")
		token := fs.String("token", "", "a bearer token, for a private catalogue")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return errors.New("usage: slip templates catalogues add [--title T] [--token TOKEN] <name> <https://.../index.json>")
		}
		var v catalogueView
		body := map[string]any{"id": fs.Arg(0), "title": cmpOr(*title, fs.Arg(0)), "url": fs.Arg(1), "token": *token}
		if err := c.do(http.MethodPost, "/api/v1/template-catalogues", body, &v); err != nil {
			return err
		}
		resp.Catalogues = []catalogueView{v}
	case "on", "off":
		id, err := one()
		if err != nil {
			return err
		}
		var v catalogueView
		if err := c.do(http.MethodPut, path(id), map[string]any{"enabled": sub == "on"}, &v); err != nil {
			return err
		}
		resp.Catalogues = []catalogueView{v}
	case "rm":
		id, err := one()
		if err != nil {
			return err
		}
		if err := c.do(http.MethodDelete, path(id), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed catalogue %s; apps deployed from its templates stay.\n", id)
		return nil
	case "refresh":
		q := ""
		if len(args) == 1 {
			q = "?id=" + url.QueryEscape(args[0])
		} else if len(args) > 1 {
			return errors.New("usage: slip templates catalogues refresh [<name>]")
		}
		if err := c.do(http.MethodPost, "/api/v1/template-catalogues/refresh"+q, nil, &resp); err != nil {
			return err
		}
	default:
		fmt.Fprint(stderr, templatesUsage)
		return fmt.Errorf("unknown catalogues command %q", sub)
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tTEMPLATES\tFETCHED\tURL")
	for _, v := range resp.Catalogues {
		state := "on"
		if !v.Enabled {
			state = "off"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\n", v.ID, state, v.Templates, cmpOr(v.FetchedAt, "never"), v.URL)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, v := range resp.Catalogues {
		if v.Enabled && v.Error != "" {
			fmt.Fprintf(stderr, "%s: last fetch failed: %s\n", v.ID, v.Error)
		}
		if len(v.Skipped) > 0 {
			fmt.Fprintf(stderr, "%s: %d templates left out, which the dashboard lists\n", v.ID, len(v.Skipped))
		}
	}
	return nil
}
