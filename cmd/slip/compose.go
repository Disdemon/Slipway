package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"
)

// Compose stacks. See docs/adr/0019-compose.md.

type stackGit struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch,omitempty"`
	Path       string `json:"path,omitempty"`
}

type stackView struct {
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	Git         *stackGit `json:"git"`
	Commit      string    `json:"commit"`
	Services    []string  `json:"services"`
	Warnings    []string  `json:"warnings"`
	Error       string    `json:"error"`
	Removed     []string  `json:"removed"`
	Update      bool      `json:"update"`
	AppliedAt   time.Time `json:"applied_at"`
	// Failed are the services that were just applied and are not as the file
	// says; an older slipd only warns about them.
	Failed []struct {
		Service string `json:"service"`
		Reason  string `json:"reason"`
	} `json:"failed"`
}

// failures says which services were not deployed.
func (st stackView) failures() []string {
	var out []string
	for _, f := range st.Failed {
		out = append(out, f.Service+": not deployed")
	}
	return out
}

// printApplied prints a stack that was just applied, and returns an error if
// some of its services were not deployed.
func printApplied(w io.Writer, st stackView) error {
	printStack(w, st, true)
	if bad := st.failures(); len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

const composeUsage = `Usage: slip compose up [--project P] [--environment E] [--name N] -f compose.yaml
       slip compose up [--project P] [--environment E] [--name N] --git URL [--branch B] [--path deploy/compose.yaml]
       slip compose [ls] [--project P] [--environment E]
       slip compose show|apply|rm [--project P] [--environment E] <name>

A Compose file deploys as a stack: each of its services becomes a Slipway
service, and a postgres, mysql, mariadb, mongo or redis service with a
password becomes a database Slipway runs and backs up. Services built from
source need the file to be in a repository (--git); a push to its branch
applies the file again.
What Slipway cannot run is left out with a warning. Services the file no
longer has keep running until you remove them with slip rm. Removing a stack
keeps its services.
`

func composeCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "up":
		return composeUp(c, args, stdout, stderr)
	case "ls":
		return composeList(c, args, stdout, stderr)
	case "show", "apply", "rm":
		fs := composeFlags("compose "+sub, stderr)
		scope := addScopeFlags(fs)
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: slip compose %s [--project P] [--environment E] <name>", sub)
		}
		ref := scope.ref(fs.Arg(0))
		switch sub {
		case "rm":
			if err := c.do(http.MethodDelete, stackPath(ref, ""), nil, nil); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Stack %s removed. Its services keep running; remove them with slip rm.\n", ref)
			return nil
		case "apply":
			var st stackView
			if err := c.do(http.MethodPost, stackPath(ref, "/apply"), nil, &st); err != nil {
				return err
			}
			return printApplied(stdout, st)
		}
		var st stackView
		if err := c.do(http.MethodGet, stackPath(ref, ""), nil, &st); err != nil {
			return err
		}
		printStack(stdout, st, false)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(stdout, composeUsage)
		return nil
	default:
		fmt.Fprint(stderr, composeUsage)
		return fmt.Errorf("unknown compose command %q", sub)
	}
}

func composeFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, composeUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	return fs
}

// stackPath is a stack's API path, followed by suffix.
func stackPath(r svcRef, suffix string) string {
	p := projectPath(r.project) + "/stacks/" + url.PathEscape(r.name) + suffix
	if !r.production() {
		p += "?environment=" + url.QueryEscape(r.env)
	}
	return p
}

func composeUp(c *client, args []string, stdout, stderr io.Writer) error {
	fs := composeFlags("compose up", stderr)
	scope := addScopeFlags(fs)
	name := fs.String("name", "", "the stack's name (default: the repository's or the file's directory's name)")
	file := fs.String("f", "", "a Compose file on this computer to deploy as it is")
	repo := fs.String("git", "", "the repository the Compose file is in")
	branch := fs.String("branch", "", "the branch (default main)")
	at := fs.String("path", "", "the file in the repository (default compose.yaml or docker-compose.yml at its root)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || (*file == "") == (*repo == "") {
		return errors.New("usage: slip compose up -f compose.yaml | --git URL [--branch B] [--path P]")
	}
	body := map[string]any{}
	guess := ""
	if *file != "" {
		if *branch != "" || *at != "" {
			return errors.New("--branch and --path go with --git")
		}
		content, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		body["content"] = string(content)
		if abs, err := filepath.Abs(*file); err == nil {
			guess = filepath.Base(filepath.Dir(abs))
		}
	} else {
		body["git"] = stackGit{Repository: *repo, Branch: *branch, Path: *at}
		guess = strings.TrimSuffix(path.Base(strings.TrimSuffix(*repo, "/")), ".git")
	}
	if *name == "" {
		*name = stackName(guess)
		if *name == "" {
			return errors.New("name the stack with --name")
		}
	}
	ref := scope.ref(*name)
	var st stackView
	if err := c.do(http.MethodPut, stackPath(ref, ""), body, &st); err != nil {
		return err
	}
	return printApplied(stdout, st)
}

// stackName makes a stack name of a directory or repository name, as
// Compose names projects: lowercase letters, digits and dashes.
func stackName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 32 {
		out = strings.TrimRight(out[:32], "-")
	}
	if out != "" && (out[0] < 'a' || out[0] > 'z') {
		return ""
	}
	return out
}

func printStack(w io.Writer, st stackView, applied bool) {
	ref := svcRef{project: st.Project, env: st.Environment, name: st.Name}
	verb := "is"
	if applied {
		verb = "applied:"
	}
	from := "a pasted file"
	if st.Kind == "slipway" {
		from = "a slipway.toml applied with slip up"
	}
	if st.Git != nil {
		from = st.Git.Repository + " " + st.Git.Path + " on " + st.Git.Branch
		if len(st.Commit) >= 12 {
			from += " at " + st.Commit[:12]
		}
	}
	fmt.Fprintf(w, "Stack %s %s %s, from %s.\n", ref, verb, strings.Join(st.Services, ", "), from)
	if st.Error != "" {
		fmt.Fprintf(w, "\nThe last change could not be applied:\n  %s\n", strings.ReplaceAll(st.Error, "\n", "\n  "))
	}
	if len(st.Warnings) > 0 {
		fmt.Fprintln(w, "\nLeft out or changed:")
		for _, warn := range st.Warnings {
			fmt.Fprintf(w, "  - %s\n", warn)
		}
	}
	if len(st.Removed) > 0 {
		fmt.Fprintf(w, "\nNo longer in the file, still running: %s\n  Remove each with: slip rm%s <name>\n",
			strings.Join(st.Removed, ", "), ref.flags())
	}
}

func composeList(c *client, args []string, stdout, stderr io.Writer) error {
	fs := composeFlags("compose ls", stderr)
	project := fs.String("project", "default", "the project whose stacks to list")
	env := fs.String("environment", "", "only this environment's stacks")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p := projectPath(*project) + "/stacks"
	if *env != "" {
		p += "?environment=" + url.QueryEscape(*env)
	}
	var resp struct {
		Stacks []stackView `json:"stacks"`
	}
	if err := c.do(http.MethodGet, p, nil, &resp); err != nil {
		return err
	}
	if len(resp.Stacks) == 0 {
		fmt.Fprintf(stdout, "No stacks in %s. Deploy a Compose file with: slip compose up --project %s -f compose.yaml\n", *project, *project)
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STACK\tSOURCE\tSERVICES\tWARNINGS\tAPPLIED")
	for _, st := range resp.Stacks {
		src := "pasted"
		if st.Git != nil {
			src = strings.TrimSuffix(strings.TrimPrefix(st.Git.Repository, "https://"), ".git") + "#" + st.Git.Branch
		}
		services := strings.Join(st.Services, ",")
		if st.Error != "" {
			services += " (last apply failed)"
		}
		ref := svcRef{project: st.Project, env: st.Environment, name: st.Name}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", ref, src, services, len(st.Warnings), st.AppliedAt.Local().Format(time.DateTime))
	}
	return tw.Flush()
}
