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

// registryLogin is a saved registry sign-in, as the API shows it.
type registryLogin struct {
	ID       string `json:"id"`
	Address  string `json:"address"`
	Username string `json:"username"`
	Services int    `json:"services"`
}

type registryLogins struct {
	Logins     []registryLogin `json:"logins"`
	OldServers []string        `json:"old_servers"`
}

const registryUsage = `Usage:
  slip registry                            List the registries Slipway is signed in to
  slip registry login ADDRESS --username NAME --password-stdin [--unchecked]
  slip registry logout ADDRESS             Forget a sign-in

Servers use a sign-in to pull private images, and builds to start from them.
ADDRESS is a registry, such as ghcr.io, docker.io or registry.example.com:5000,
or a part of one, such as ghcr.io/acme; of several that cover an image, the
longest is used. Signing in again to the same address replaces the password.
Slipway checks the password with the registry first; --unchecked saves it
although Slipway cannot reach the registry, for one only the servers reach.

Passwords:
  ghcr.io              your GitHub user name, and a personal access token
                       (classic) with the read:packages scope
  docker.io            your Docker ID, and an access token that may read
  registry.gitlab.com  your user name, and an access or deploy token with the
                       read_registry scope
`

// registryCommand manages the sign-ins to registries of private images.
func registryCommand(c *client, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "ls" || args[0] == "list" {
		return registryList(c, stdout)
	}
	switch args[0] {
	case "login":
		return registryLogIn(c, args[1:], stdout, stderr)
	case "logout", "rm", "remove":
		if len(args) != 2 {
			return errors.New("usage: slip registry logout ADDRESS")
		}
		all, err := fetchRegistries(c)
		if err != nil {
			return err
		}
		want := strings.ToLower(strings.Trim(strings.TrimPrefix(args[1], "https://"), "/"))
		for _, l := range all.Logins {
			if l.Address != want && l.ID != args[1] {
				continue
			}
			if err := c.do(http.MethodDelete, "/api/v1/registries/"+url.PathEscape(l.ID), nil, nil); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "Signed out of %s.\n", l.Address)
			if l.Services > 0 {
				fmt.Fprintf(stdout, "%d service(s) pulled with it: they keep running, but a new deploy of a private image fails.\n", l.Services)
			}
			return nil
		}
		return fmt.Errorf("no sign-in for %q; list them with: slip registry", args[1])
	case "help", "-h", "--help":
		fmt.Fprint(stdout, registryUsage)
		return nil
	}
	fmt.Fprint(stderr, registryUsage)
	return fmt.Errorf("unknown registry command %q", args[0])
}

func fetchRegistries(c *client) (registryLogins, error) {
	var out registryLogins
	err := c.do(http.MethodGet, "/api/v1/registries", nil, &out)
	return out, err
}

func registryList(c *client, stdout io.Writer) error {
	all, err := fetchRegistries(c)
	if err != nil {
		return err
	}
	if len(all.Logins) == 0 {
		fmt.Fprintln(stdout, "Not signed in to any registry: only public images can be pulled. Sign in with: slip registry login ghcr.io --username NAME --password-stdin")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ADDRESS\tUSER\tSERVICES")
	for _, l := range all.Logins {
		fmt.Fprintf(tw, "%s\t%s\t%d\n", l.Address, l.Username, l.Services)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(all.OldServers) > 0 {
		fmt.Fprintf(stdout, "\nThese servers run an older agent, which cannot sign in. Upgrade them first: %s\n", strings.Join(all.OldServers, ", "))
	}
	return nil
}

func registryLogIn(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("registry login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, registryUsage+"\nFlags:\n"); fs.PrintDefaults() }
	username := fs.String("username", "", "the user name to sign in with")
	passwordStdin := fs.Bool("password-stdin", false, "read the password or access token from standard input")
	unchecked := fs.Bool("unchecked", false, "save it although Slipway cannot reach the registry")
	// The address may come before or after the flags.
	var address string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		address, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if address == "" && fs.NArg() == 1 {
		address = fs.Arg(0)
	} else if fs.NArg() != 0 || address == "" {
		return errors.New("usage: slip registry login ADDRESS --username NAME --password-stdin")
	}
	if *username == "" {
		return errors.New("--username is needed")
	}
	if !*passwordStdin {
		return fmt.Errorf("give the password or access token on standard input with --password-stdin, such as: echo $TOKEN | slip registry login %s --username %s --password-stdin", address, *username)
	}
	// Not one word, as other tokens: some registries take a whole key file.
	raw, err := io.ReadAll(io.LimitReader(stdin, 64<<10))
	if err != nil {
		return err
	}
	password := strings.TrimSpace(string(raw))
	if password == "" {
		return errors.New("--password-stdin: standard input is empty")
	}
	var l registryLogin
	if err := c.do(http.MethodPost, "/api/v1/registries", map[string]any{"address": address, "username": *username, "password": password, "unchecked": *unchecked}, &l); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Signed in to %s as %s.\n", l.Address, l.Username)
	return nil
}
