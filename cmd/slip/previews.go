package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// Preview environments. See docs/adr/0009-preview-environments.md.

type previewSettings struct {
	Base       string            `json:"base,omitempty"`
	Domain     string            `json:"domain"`
	TTLSeconds int64             `json:"ttl_seconds,omitempty"`
	Max        int               `json:"max,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	SleepAfter int               `json:"sleep_after_minutes,omitempty"`
}

type previewView struct {
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	Kind        string    `json:"kind"`
	Repository  string    `json:"repository"`
	PR          int       `json:"pr"`
	Service     string    `json:"service"`
	Image       string    `json:"image"`
	Branch      string    `json:"branch"`
	Commit      string    `json:"commit"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Author      string    `json:"author"`
	UpdatedAt   time.Time `json:"updated_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// of says what a preview is of.
func (p previewView) of() string {
	switch p.Kind {
	case "branch":
		return "branch " + p.Branch
	case "image":
		return p.Service + " with " + p.Image
	}
	return fmt.Sprintf("%s#%d", p.Repository, p.PR)
}

const previewsUsage = `Usage: slip previews [--project P]
       slip previews create --project P --branch B|--image I <service>
       slip previews enable --project P --domain D [--base production] [--ttl 72h] [--max 5]
       slip previews env --project P
       slip previews env set|unset --project P KEY=VALUE...|KEY...
       slip previews rm --project P <environment>
       slip previews disable --project P

With previews on, each pull request into a git service's branch gets an
environment of its own, pr-<N>: a copy of the base environment, built from
the pull request and served at <service>-<project>-pr-<N>.<domain>. Point a
wildcard DNS record for the domain at your servers.

slip previews create makes one of any other branch of a service's repository,
which then follows its pushes, or of an image in the service's place. Run it
again to bring that preview up to date and start its time over.

Previews start with
empty volumes and get the base's variables but never its secrets, so keep
passwords and keys as secrets (slip env set --secret). Variables set with
slip previews env set apply to every preview.
`

func previewsCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "":
		return previewsList(c, args, stdout, stderr)
	case "create":
		return previewsCreate(c, args, stdout, stderr)
	case "enable":
		return previewsEnable(c, args, stdout, stderr)
	case "env":
		return previewsEnv(c, args, stdout, stderr)
	case "rm":
		fs := previewFlags("previews rm", stderr)
		project := fs.String("project", "default", "project the preview belongs to")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New("usage: slip previews rm --project P <environment>")
		}
		env := fs.Arg(0)
		if p, e, ok := strings.Cut(env, "/"); ok {
			*project, env = p, e // shop/pr-12, as slip previews lists it
		}
		if err := c.do(http.MethodDelete, projectPath(*project)+"/previews/"+url.PathEscape(env), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Preview %s/%s removed.", *project, env)
		if strings.HasPrefix(env, "pr-") {
			fmt.Fprint(stdout, " A push to its pull request makes it again.")
		}
		fmt.Fprintln(stdout)
		return nil
	case "disable":
		fs := previewFlags("previews disable", stderr)
		project := fs.String("project", "", "project to turn previews off for")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *project == "" || fs.NArg() != 0 {
			return errors.New("usage: slip previews disable --project P")
		}
		if err := c.do(http.MethodDelete, projectPath(*project)+"/previews", nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Previews are off for %s, and its previews were removed.\n", *project)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(stdout, previewsUsage)
		return nil
	default:
		fmt.Fprint(stderr, previewsUsage)
		return fmt.Errorf("unknown previews command %q", sub)
	}
}

func previewFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, previewsUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	return fs
}

func projectPath(project string) string {
	return "/api/v1/projects/" + url.PathEscape(project)
}

func previewsList(c *client, args []string, stdout, stderr io.Writer) error {
	fs := previewFlags("previews", stderr)
	project := fs.String("project", "", "only this project's previews")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := "/api/v1/previews"
	if *project != "" {
		path = projectPath(*project) + "/previews"
	}
	var resp struct {
		Previews []previewView `json:"previews"`
	}
	if err := c.do(http.MethodGet, path, nil, &resp); err != nil {
		return err
	}
	if len(resp.Previews) == 0 {
		fmt.Fprintln(stdout, "No previews. Turn them on with: slip previews enable --project P --domain preview.example.com")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PREVIEW\tOF\tCOMMIT\tEXPIRES")
	for _, p := range resp.Previews {
		commit := p.Commit
		if len(commit) > 12 {
			commit = commit[:12]
		}
		of := p.of()
		if p.Title != "" {
			of += " " + clipText(p.Title, 40)
		}
		fmt.Fprintf(tw, "%s/%s\t%s\t%s\t%s\n", p.Project, p.Environment, of, orDash(commit), p.ExpiresAt.Local().Format(time.DateTime))
	}
	return tw.Flush()
}

// previewsCreate previews a branch or an image.
func previewsCreate(c *client, args []string, stdout, stderr io.Writer) error {
	fs := previewFlags("previews create", stderr)
	project := fs.String("project", "default", "project the service belongs to")
	branch := fs.String("branch", "", "branch of the service's repository to build")
	image := fs.String("image", "", "image to run in the service's place, such as acme/web:2.0-rc1")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || (*branch == "") == (*image == "") {
		return errors.New("usage: slip previews create --project P --branch B|--image I <service>")
	}
	var made struct {
		Preview  previewView `json:"preview"`
		Created  bool        `json:"created"`
		Building []string    `json:"building"`
		Notes    []string    `json:"notes"`
	}
	if err := c.do(http.MethodPost, projectPath(*project)+"/previews",
		map[string]string{"service": fs.Arg(0), "branch": *branch, "image": *image}, &made); err != nil {
		return err
	}
	p, verb := made.Preview, "updated"
	if made.Created {
		verb = "created"
	}
	fmt.Fprintf(stdout, "Preview %s/%s of %s %s. It is removed %s.\n", p.Project, p.Environment, p.of(), verb, p.ExpiresAt.Local().Format(time.DateTime))
	if len(made.Building) > 0 {
		fmt.Fprintf(stdout, "Building %s.\n", strings.Join(made.Building, ", "))
	}
	for _, n := range made.Notes {
		fmt.Fprintf(stdout, "Note: %s\n", n)
	}
	fmt.Fprintf(stdout, "See its addresses with: slip ps --project %s --env %s\n", p.Project, p.Environment)
	return nil
}

// shortDuration prints 72h rather than 72h0m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	// Only whole minutes end in "0s" that can go: 1m30s keeps its seconds.
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	if s == "" {
		return "0s"
	}
	return s
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// currentPreviewSettings returns a project's preview settings, or nil if
// previews are off.
func currentPreviewSettings(c *client, project string) (*previewSettings, error) {
	var resp struct {
		Projects []struct {
			Name     string           `json:"name"`
			Previews *previewSettings `json:"previews"`
		} `json:"projects"`
	}
	if err := c.do(http.MethodGet, "/api/v1/projects", nil, &resp); err != nil {
		return nil, err
	}
	for _, p := range resp.Projects {
		if p.Name == project {
			return p.Previews, nil
		}
	}
	return nil, fmt.Errorf("no project %q", project)
}

func previewsEnable(c *client, args []string, stdout, stderr io.Writer) error {
	fs := previewFlags("previews enable", stderr)
	project := fs.String("project", "", "project whose pull requests get previews")
	domain := fs.String("domain", "", "domain the previews are served under, e.g. preview.example.com")
	base := fs.String("base", "", "environment the previews copy (default production)")
	ttl := fs.Duration("ttl", 0, "remove a preview this long after its last push (default 72h)")
	max := fs.Int("max", 0, "most previews at once (default 5)")
	sleep := fs.String("sleep-after", "", "put previews to sleep after this long without a visitor, such as 15m; \"never\" to do as the services they copy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *project == "" || fs.NArg() != 0 {
		fs.Usage()
		return errors.New("previews enable needs --project")
	}
	cur, err := currentPreviewSettings(c, *project)
	if err != nil {
		return err
	}
	s := previewSettings{}
	if cur != nil {
		s = *cur // keep what is not given
	}
	if *domain != "" {
		s.Domain = *domain
	}
	if s.Domain == "" {
		return errors.New("previews enable needs --domain")
	}
	if *base != "" {
		s.Base = *base
	}
	if *ttl != 0 {
		s.TTLSeconds = int64(ttl.Seconds())
	}
	if *max != 0 {
		s.Max = *max
	}
	if *sleep != "" {
		if s.SleepAfter, err = sleepMinutes(*sleep); err != nil {
			return err
		}
	}
	var p struct {
		Previews previewSettings `json:"previews"`
	}
	if err := c.do(http.MethodPut, projectPath(*project)+"/previews", s, &p); err != nil {
		return err
	}
	got := p.Previews
	if got.Base == "" {
		got.Base = defaultEnvironment
	}
	fmt.Fprintf(stdout, "Previews are on for %s: each pull request gets a copy of %s, served at\n"+
		"<service>-%s-pr-<N>.%s, for %s after its last push, at most %d at once.\n",
		*project, got.Base, *project, got.Domain, shortDuration(time.Duration(got.TTLSeconds)*time.Second), got.Max)
	fmt.Fprintf(stdout, "\nPoint a wildcard DNS record, *.%s, at your servers. Each service's webhook\n"+
		"must send pull requests: see slip webhook --project %s <service>.\n", got.Domain, *project)
	fmt.Fprintf(stdout, "\nPreviews get %s's variables but not its secrets. Keep passwords and keys as\n"+
		"secrets so previews never see them: slip env set --project %s --secret <service> KEY=VALUE\n", got.Base, *project)
	return nil
}

func previewsEnv(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 && (args[0] == "set" || args[0] == "unset") {
		sub, args = args[0], args[1:]
	}
	fs := previewFlags("previews env", stderr)
	project := fs.String("project", "", "project whose preview overrides to show or change")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *project == "" || (sub == "" && fs.NArg() != 0) || (sub != "" && fs.NArg() == 0) {
		fs.Usage()
		return errors.New("previews env needs --project, and with set or unset what to change")
	}
	cur, err := currentPreviewSettings(c, *project)
	if err != nil {
		return err
	}
	if cur == nil {
		return fmt.Errorf("previews are off for %s; turn them on with: slip previews enable --project %s --domain <domain>", *project, *project)
	}
	if sub == "" {
		keys := make([]string, 0, len(cur.Env))
		for k := range cur.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			fmt.Fprintf(stdout, "%s's previews set no variables of their own; they run with %s's, without its secrets.\n",
				*project, orDash(cur.Base))
		}
		for _, k := range keys {
			fmt.Fprintf(stdout, "%s=%s\n", k, cur.Env[k])
		}
		return nil
	}
	env := map[string]string{}
	for k, v := range cur.Env {
		env[k] = v
	}
	for _, a := range fs.Args() {
		if sub == "set" {
			k, v, ok := strings.Cut(a, "=")
			if !ok || k == "" {
				return fmt.Errorf("%q: want KEY=VALUE", a)
			}
			env[k] = v
			continue
		}
		if _, ok := env[a]; !ok {
			return fmt.Errorf("%s's previews do not override %s", *project, a)
		}
		delete(env, a)
	}
	cur.Env = env
	if err := c.do(http.MethodPut, projectPath(*project)+"/previews", cur, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Saved. Previews of %s take it on their next push.\n", *project)
	return nil
}
