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
	"time"
)

// Environments. See docs/adr/0010-environments-and-variables.md.

// projectView is a project as the API returns it.
type projectView struct {
	Name         string            `json:"name"`
	CreatedAt    time.Time         `json:"created_at"`
	Environments []environmentView `json:"environments"`
	Previews     *previewSettings  `json:"previews"`
}

type environmentView struct {
	Name      string       `json:"name"`
	CreatedAt time.Time    `json:"created_at"`
	Preview   *previewView `json:"preview"`
}

const environmentsUsage = `Usage: slip environments [--project P]
       slip environments create [--project P] [--from ENV] NAME
       slip environments rm [--project P] NAME

A project's services run in environments. Every project has production; make
others, such as staging, empty or as a copy of one: --from production copies
its services and variables, but not its secrets, domains or host ports.
Services in an environment reach each other by name, and their volumes are
their own. Address a service in one with --environment, as in:
  slip env set --project shop --environment staging --secret db PASSWORD
`

func environmentsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("environments "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, environmentsUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	project := fs.String("project", "default", "project the environments belong to")
	var from *string
	if sub == "create" {
		from = fs.String("from", "", "environment to copy; by default the new one is empty")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch sub {
	case "":
		if fs.NArg() != 0 {
			fs.Usage()
			return errors.New("slip environments takes no arguments")
		}
		return listEnvironments(c, *project, stdout)
	case "create":
		if fs.NArg() != 1 {
			fs.Usage()
			return errors.New("environments create needs a name")
		}
		var out struct {
			Services []serviceView `json:"services"`
			Building []string      `json:"building"`
			Notes    []string      `json:"notes"`
		}
		name := fs.Arg(0)
		if err := c.do(http.MethodPost, projectPath(*project)+"/environments", map[string]string{"name": name, "from": *from}, &out); err != nil {
			return err
		}
		if *from == "" {
			fmt.Fprintf(stdout, "Environment %s/%s created. Add a service with: slip run --project %s --environment %s --name web ...\n",
				*project, name, *project, name)
		} else {
			fmt.Fprintf(stdout, "Environment %s/%s created from %s, with %d service(s).\n", *project, name, *from, len(out.Services))
		}
		if len(out.Building) > 0 {
			fmt.Fprintf(stdout, "Building %s; follow with: slip builds --project %s --environment %s %s\n",
				strings.Join(out.Building, ", "), *project, name, out.Building[0])
		}
		for _, n := range out.Notes {
			fmt.Fprintf(stdout, "Note: %s\n", n)
		}
		return nil
	case "rm":
		if fs.NArg() != 1 {
			fs.Usage()
			return errors.New("environments rm needs a name")
		}
		name := fs.Arg(0)
		if err := c.do(http.MethodDelete, projectPath(*project)+"/environments/"+url.PathEscape(name), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Environment %s/%s removed, with its services. Their volumes are kept on their servers.\n", *project, name)
		return nil
	case "help":
		fmt.Fprint(stdout, environmentsUsage)
		return nil
	default:
		fmt.Fprint(stderr, environmentsUsage)
		return fmt.Errorf("unknown environments command %q", sub)
	}
}

func listEnvironments(c *client, project string, stdout io.Writer) error {
	var resp struct {
		Projects []projectView `json:"projects"`
	}
	if err := c.do(http.MethodGet, "/api/v1/projects", nil, &resp); err != nil {
		return err
	}
	var services struct {
		Services []serviceView `json:"services"`
	}
	if err := c.do(http.MethodGet, projectPath(project)+"/services", nil, &services); err != nil {
		return err
	}
	count := map[string]int{}
	for _, s := range services.Services {
		count[s.Environment]++
	}
	for _, p := range resp.Projects {
		if p.Name != project {
			continue
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ENVIRONMENT\tSERVICES\tCREATED\tNOTE")
		for _, e := range p.Environments {
			note := ""
			if pv := e.Preview; pv != nil {
				note = fmt.Sprintf("preview of %s#%d, expires %s", pv.Repository, pv.PR, pv.ExpiresAt.Local().Format(time.DateTime))
			}
			fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", e.Name, count[e.Name], e.CreatedAt.Local().Format(time.DateTime), orDash(note))
		}
		return tw.Flush()
	}
	return fmt.Errorf("no project %q", project)
}
