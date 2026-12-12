package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
)

// gitConnection is a saved connection to a git host, as the API shows it.
type gitConnection struct {
	ID        string `json:"id"`
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url"`
	Workspace string `json:"workspace"`
	Account   string `json:"account"`
	HookURL   string `json:"hook_url"`
}

func (g gitConnection) where() string {
	if g.Workspace != "" {
		return g.BaseURL + "/" + g.Workspace
	}
	return g.BaseURL
}

const gitUsage = `Usage:
  slip git                                 List the git hosts Slipway is connected to
  slip git connect gitlab|gitea|bitbucket [--url URL] [--workspace NAME] --token-stdin
  slip git repos HOST                      List the repositories a connection reaches
  slip git disconnect HOST                 Forget a connection and remove its webhooks

A connection is an access token for GitLab (gitlab.com or your own), Gitea or
Forgejo, or a Bitbucket Cloud workspace. With it Slipway clones private
repositories, adds its webhook to each repository a service builds, marks
commits with their build and deploy, and comments preview links on merge and
pull requests. HOST is a connection's ID or address. GitHub connects through
its App: slip github.

Tokens:
  GitLab     a personal, group or project access token with the api scope;
             Maintainer, to add webhooks
  Gitea      an access token with write:repository and write:issue, of a
             user who administers the repositories
  Bitbucket  a workspace access token with repository, pull request and
             webhook scopes (admin scopes to check fork authors)
`

// gitCommand manages the connections to git hosts besides GitHub.
func gitCommand(c *client, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "ls" || args[0] == "list" {
		return gitList(c, stdout)
	}
	switch args[0] {
	case "connect":
		return gitConnect(c, args[1:], stdout, stderr)
	case "repos", "repositories":
		if len(args) != 2 {
			return fmt.Errorf("usage: slip git repos HOST")
		}
		return gitRepos(c, args[1], stdout)
	case "disconnect", "rm", "remove":
		if len(args) != 2 {
			return fmt.Errorf("usage: slip git disconnect HOST")
		}
		g, err := findConnection(c, args[1])
		if err != nil {
			return err
		}
		if err := c.do(http.MethodDelete, "/api/v1/git/connections/"+url.PathEscape(g.ID), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Disconnected %s; its webhooks are being removed.\n", g.where())
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(stdout, gitUsage)
		return nil
	}
	fmt.Fprint(stderr, gitUsage)
	return fmt.Errorf("unknown git command %q", args[0])
}

func gitList(c *client, stdout io.Writer) error {
	var list []gitConnection
	if err := c.do(http.MethodGet, "/api/v1/git/connections", nil, &list); err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintln(stdout, "No git hosts are connected. Connect one with: slip git connect gitlab --token-stdin")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tPROVIDER\tADDRESS\tACCOUNT")
	for _, g := range list {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", g.ID, g.Provider, g.where(), g.Account)
	}
	return tw.Flush()
}

func gitConnect(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("git connect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, gitUsage+"\nFlags:\n"); fs.PrintDefaults() }
	addr := fs.String("url", "", "the host's address, such as https://git.example.com (gitlab.com and bitbucket.org by default)")
	workspace := fs.String("workspace", "", "the Bitbucket workspace the token belongs to")
	tokenStdin := fs.Bool("token-stdin", false, "read the access token from standard input")
	// The provider may come before or after the flags.
	var provider string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		provider, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if provider == "" && fs.NArg() == 1 {
		provider = fs.Arg(0)
	} else if fs.NArg() != 0 || provider == "" {
		return fmt.Errorf("usage: slip git connect gitlab|gitea|bitbucket [--url URL] [--workspace NAME] --token-stdin")
	}
	if !*tokenStdin {
		return fmt.Errorf("give the access token on standard input with --token-stdin, such as: echo $TOKEN | slip git connect %s --token-stdin", provider)
	}
	token, err := readToken()
	if err != nil {
		return fmt.Errorf("--token-stdin: give one token on standard input")
	}
	req := map[string]string{"provider": provider, "url": *addr, "workspace": *workspace, "token": token}
	var g gitConnection
	if err := c.do(http.MethodPost, "/api/v1/git/connections", req, &g); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Connected %s as %s.\n", g.where(), g.Account)
	if g.HookURL == "" {
		fmt.Fprintln(stdout, "slipd has no public URL, so Slipway adds no webhooks: start it with --public-url\n"+
			"to build on every push.")
	} else {
		fmt.Fprintln(stdout, "Slipway adds its webhook to each repository a service builds from it.")
	}
	return nil
}

func gitRepos(c *client, host string, stdout io.Writer) error {
	g, err := findConnection(c, host)
	if err != nil {
		return err
	}
	var repos []struct {
		FullName      string `json:"full_name"`
		URL           string `json:"url"`
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
	}
	if err := c.do(http.MethodGet, "/api/v1/git/connections/"+url.PathEscape(g.ID)+"/repositories", nil, &repos); err != nil {
		return err
	}
	if len(repos) == 0 {
		fmt.Fprintf(stdout, "The token reaches no repositories on %s.\n", g.where())
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REPOSITORY\tBRANCH\tVISIBILITY\tURL")
	for _, r := range repos {
		vis := "public"
		if r.Private {
			vis = "private"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.FullName, r.DefaultBranch, vis, r.URL)
	}
	return tw.Flush()
}

// findConnection finds a connection by its ID, its address, or its
// address's host name.
func findConnection(c *client, host string) (gitConnection, error) {
	var list []gitConnection
	if err := c.do(http.MethodGet, "/api/v1/git/connections", nil, &list); err != nil {
		return gitConnection{}, err
	}
	want := strings.TrimSuffix(strings.ToLower(host), "/")
	var found []gitConnection
	for _, g := range list {
		u, _ := url.Parse(g.BaseURL)
		if g.ID == host || strings.ToLower(g.where()) == want || strings.ToLower(g.BaseURL) == want || (u != nil && u.Host == want) ||
			(g.Workspace != "" && g.Workspace == want) {
			found = append(found, g)
		}
	}
	switch len(found) {
	case 0:
		return gitConnection{}, fmt.Errorf("no git connection %q; see slip git", host)
	case 1:
		return found[0], nil
	}
	return gitConnection{}, fmt.Errorf("%q names %d connections; give its ID, from slip git", host, len(found))
}
