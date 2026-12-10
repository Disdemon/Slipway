package main

import (
	"fmt"
	"io"
	"net/http"
	"text/tabwriter"
)

// githubCommand shows the GitHub App, or with "repos" the repositories it
// reaches. The app is made in the dashboard: GitHub's pages need a browser.
func githubCommand(c *client, args []string, stdout io.Writer) error {
	if len(args) == 1 && (args[0] == "repos" || args[0] == "repositories") {
		var repos []struct {
			FullName      string `json:"full_name"`
			URL           string `json:"url"`
			DefaultBranch string `json:"default_branch"`
			Private       bool   `json:"private"`
		}
		if err := c.do(http.MethodGet, "/api/v1/github/repositories", nil, &repos); err != nil {
			return err
		}
		if len(repos) == 0 {
			fmt.Fprintln(stdout, "The GitHub App reaches no repositories yet.")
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
	if len(args) != 0 {
		return fmt.Errorf("usage: slip github [repos]")
	}
	var info struct {
		Connected bool `json:"connected"`
		App       *struct {
			Name    string `json:"name"`
			HTMLURL string `json:"html_url"`
			Owner   string `json:"owner"`
		} `json:"app"`
		Installations []struct {
			Account             string `json:"account"`
			RepositorySelection string `json:"repository_selection"`
			Suspended           bool   `json:"suspended"`
		} `json:"installations"`
		InstallURL string `json:"install_url"`
		WebhookURL string `json:"webhook_url"`
		Blocked    string `json:"blocked"`
	}
	if err := c.do(http.MethodGet, "/api/v1/github", nil, &info); err != nil {
		return err
	}
	if !info.Connected {
		fmt.Fprintln(stdout, "GitHub is not connected.")
		if info.Blocked != "" {
			fmt.Fprintln(stdout, info.Blocked+".")
		}
		fmt.Fprintf(stdout, "Connect it in the dashboard: %s/settings\n", c.base)
		return nil
	}
	fmt.Fprintf(stdout, "GitHub App:  %s (%s), owned by %s\n", info.App.Name, info.App.HTMLURL, info.App.Owner)
	fmt.Fprintf(stdout, "Webhook:     %s\n", info.WebhookURL)
	if len(info.Installations) == 0 {
		fmt.Fprintf(stdout, "\nIt is not installed anywhere yet. Install it: %s\n", info.InstallURL)
		return nil
	}
	fmt.Fprintln(stdout, "\nInstalled on:")
	for _, in := range info.Installations {
		what := "all repositories"
		if in.RepositorySelection == "selected" {
			what = "selected repositories"
		}
		if in.Suspended {
			what += ", suspended"
		}
		fmt.Fprintf(stdout, "  %s (%s)\n", in.Account, what)
	}
	fmt.Fprintf(stdout, "\nInstall it on another account: %s\n", info.InstallURL)
	return nil
}
