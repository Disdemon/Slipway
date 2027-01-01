package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
)

const addressUsage = `Usage:
  slip address              The dashboard's addresses, and whether each works
  slip address add <domain> Open the dashboard at another domain too; it becomes the main
                            address once it leads here
  slip address main <domain>
                            Use one for links, webhooks and invitations
  slip address rm <domain>  Stop using one

The address Slipway was installed with always works. A domain in a Cloudflare
zone that Slipway knows (slip dns) gets its record by itself; for another one,
slip address says which record to add. Only an Owner can change addresses.
A passkey belongs to the address it was made at.`

// panelAddresses is what the API says about them.
type panelAddresses struct {
	Addresses []struct {
		URL       string `json:"url"`
		Domain    string `json:"domain"`
		Installed bool   `json:"installed"`
		Main      bool   `json:"main"`
		State     string `json:"state"`
		Message   string `json:"message"`
		DNS       *struct {
			State   string `json:"state"`
			Zone    string `json:"zone"`
			Message string `json:"message"`
		} `json:"dns"`
	} `json:"addresses"`
	Server  string `json:"server"`
	Blocked string `json:"blocked"`
	Hooks   string `json:"hooks"`
}

func addressCommand(c *client, args []string, stdout, stderr io.Writer) error {
	const path = "/api/v1/addresses"
	var a panelAddresses
	if len(args) == 0 || len(args) == 1 && (args[0] == "list" || args[0] == "ls") {
		if err := c.do(http.MethodGet, path, nil, &a); err != nil {
			return err
		}
		return a.print(stdout)
	}
	if len(args) != 2 {
		return errors.New(addressUsage)
	}
	// People paste what their browser shows.
	domain := strings.ToLower(args[1])
	if _, rest, ok := strings.Cut(domain, "://"); ok {
		domain = rest
	}
	domain, _, _ = strings.Cut(domain, "/")
	one := path + "/" + url.PathEscape(domain)
	var err error
	switch args[0] {
	case "add":
		if err = c.do(http.MethodPut, one, nil, &a); err == nil {
			fmt.Fprintf(stdout, "Added %s. It becomes the main address once it leads here.\n\n", domain)
		}
	case "main":
		if err = c.do(http.MethodPost, one+"/main", nil, &a); err == nil {
			fmt.Fprintf(stdout, "%s is the main address now.\n\n", domain)
		}
	case "rm", "remove":
		if err = c.do(http.MethodDelete, one, nil, &a); err == nil {
			fmt.Fprintf(stdout, "The dashboard no longer opens at %s.\n\n", domain)
			if u, uerr := url.Parse(c.base); uerr == nil && strings.EqualFold(u.Hostname(), domain) {
				fmt.Fprintf(stderr, "This computer signed in there. Sign in at another address: slip --server URL login\n")
			}
		}
	default:
		return errors.New(addressUsage)
	}
	if err != nil {
		return err
	}
	return a.print(stdout)
}

func (a panelAddresses) print(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ADDRESS\tMAIN\tSTATE")
	for _, d := range a.Addresses {
		main := ""
		if d.Main {
			main = "yes"
		}
		state := d.State
		if d.Installed {
			state = "always works"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", d.URL, main, orDash(state))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, d := range a.Addresses {
		if d.State == "" || d.State == "working" {
			continue
		}
		fmt.Fprintln(w)
		switch {
		case d.DNS != nil && d.DNS.State == "managed":
			fmt.Fprintf(w, "%s: its DNS is set at Cloudflare; it works once the internet knows.\n", d.Domain)
		case d.DNS != nil && d.DNS.Zone != "" && d.DNS.Message != "":
			fmt.Fprintf(w, "%s: %s\n", d.Domain, d.DNS.Message)
		case a.Server != "":
			kind := "A"
			if strings.Contains(a.Server, ":") {
				kind = "AAAA"
			}
			fmt.Fprintf(w, "%s: add this DNS record: %s %s %s\n", d.Domain, kind, d.Domain, a.Server)
		default:
			fmt.Fprintf(w, "%s: point it at the public address of the server the dashboard runs on.\n", d.Domain)
		}
		if d.Message != "" {
			fmt.Fprintf(w, "  %s\n", d.Message)
		}
	}
	if more := cmp.Or(a.Blocked, a.Hooks); more != "" {
		fmt.Fprintf(w, "\n%s\n", more)
	}
	return nil
}
