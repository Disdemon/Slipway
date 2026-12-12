package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

const dbPublicUsage = `usage:
  slip db public [--project P] [--environment E] [--cert-out FILE] <name>
                         Show its public port, and save its TLS certificate
  slip db public on [--allow IP,NETWORK,...] [...] <name>
                         Open it on a port Slipway picks, to the addresses
                         allowed (any when none are), with TLS on; again,
                         to change the allowlist
  slip db public off [...] <name>
                         Close the port; services in its environment still
                         connect as before`

// publicView is a database's public access as the API shows it.
type publicView struct {
	Port           int      `json:"port"`
	Allow          []string `json:"allow"`
	Host           string   `json:"host"`
	Cert           string   `json:"cert"`
	URL            string   `json:"url"`
	PasswordSecret string   `json:"password_secret"`
}

// dbPublic shows, opens or closes a database's public port; see
// docs/adr/0036-public-databases.md.
func dbPublic(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 && (args[0] == "on" || args[0] == "off" || args[0] == "help") {
		sub, args = args[0], args[1:]
	}
	if sub == "help" {
		fmt.Fprintln(stdout, dbPublicUsage)
		return nil
	}
	fs := flag.NewFlagSet("db public "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	allow := fs.String("allow", "", "comma-separated IPv4 addresses or networks that may connect (with on)")
	certOut := fs.String("cert-out", "", "save its TLS certificate to this file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New(dbPublicUsage)
	}
	if *allow != "" && sub != "on" {
		return errors.New("--allow goes with slip db public on")
	}
	ref := scope.ref(fs.Arg(0))
	var svc struct {
		Name     string      `json:"name"`
		Database *struct{}   `json:"database"`
		Public   *publicView `json:"public"`
	}
	if sub == "" {
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		if svc.Database == nil {
			return fmt.Errorf("%s is not a database", ref)
		}
	} else {
		list := []string{}
		for _, a := range strings.Split(*allow, ",") {
			if a = strings.TrimSpace(a); a != "" {
				list = append(list, a)
			}
		}
		body := map[string]any{"enabled": sub == "on", "allow": list}
		if err := c.do(http.MethodPut, ref.path("/public"), body, &svc); err != nil {
			return err
		}
	}
	p := svc.Public
	if p == nil {
		fmt.Fprintf(stdout, "%s has no public port; services in %s reach it privately.\n", ref, ref.envLabel())
		if sub == "" {
			fmt.Fprintf(stdout, "Open it with: slip db public on%s %s\n", ref.flags(), ref.name)
		}
		return nil
	}
	host := p.Host
	if host == "" {
		host = "<its server's address>"
	}
	fmt.Fprintf(stdout, "%s is public on %s:%d, with TLS.\n", ref, host, p.Port)
	if len(p.Allow) == 0 {
		fmt.Fprintln(stdout, "Any address may connect; its password protects it. Limit that with --allow.")
	} else {
		fmt.Fprintf(stdout, "Only these may connect: %s\n", strings.Join(p.Allow, ", "))
	}
	if p.URL != "" {
		fmt.Fprintf(stdout, "Connect with: %s\n", p.URL)
		fmt.Fprintf(stdout, "  PASSWORD is the value of its secret %s.\n", p.PasswordSecret)
	}
	if *certOut != "" {
		if err := os.WriteFile(*certOut, []byte(p.Cert), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Saved its TLS certificate to %s; clients that check the server trust it as the CA.\n", *certOut)
	}
	return nil
}
