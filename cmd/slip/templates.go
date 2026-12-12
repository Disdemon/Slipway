package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
)

// Templates. See docs/adr/0021-templates.md.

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
	File        string          `json:"file"`
}

const templatesUsage = `Usage: slip templates [ls]
       slip templates show <template>
       slip templates deploy [--project P] [--environment E] [--name N] --domain D [--set KEY=VALUE]... <template>

Templates deploy a maintained app, with its databases, in one step: each is
a slipway.toml tested by CI every week. --domain is where the app answers;
--set gives a template's other inputs, which slip templates show lists.
Passwords and keys it generates for you are printed once, when it is
deployed: keep them.
`

func templatesCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "ls":
		return listTemplates(c, stdout)
	case "show":
		if len(args) != 1 {
			return errors.New("usage: slip templates show <template>")
		}
		var t templateView
		if err := c.do(http.MethodGet, "/api/v1/templates/"+url.PathEscape(args[0]), nil, &t); err != nil {
			return err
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
	case "help", "-h", "--help":
		fmt.Fprint(stdout, templatesUsage)
		return nil
	default:
		fmt.Fprint(stderr, templatesUsage)
		return fmt.Errorf("unknown templates command %q", sub)
	}
}

func listTemplates(c *client, stdout io.Writer) error {
	var resp struct {
		Templates []templateView `json:"templates"`
	}
	if err := c.do(http.MethodGet, "/api/v1/templates", nil, &resp); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TEMPLATE\tCATEGORY\tDESCRIPTION")
	for _, t := range resp.Templates {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", t.Name, t.Category, t.Description)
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: slip templates deploy [--project P] --domain D [--set KEY=VALUE]... <template>")
	}
	if *domain != "" {
		inputs["domain"] = *domain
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
	if err := c.do(http.MethodPost, projectPath(ref.project)+"/templates/"+url.PathEscape(fs.Arg(0)), body, &out); err != nil {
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
