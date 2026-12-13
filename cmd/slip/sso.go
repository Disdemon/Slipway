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

const ssoUsage = `usage:
  slip sso                                      List single sign-on providers and their callback URLs
  slip sso set google|github|oidc --client-id ID --client-secret-stdin
       [--issuer URL] [--name NAME] [--trust-email]
       [--join-domains D,E] [--join-orgs O,P] [--join-role developer|viewer] [--join-projects P,Q]
                                                Set a provider up, or change it (the secret is kept if not given)
  slip sso rm google|github|oidc                Remove a provider and unlink the accounts there
  slip sso require [on|off]                     Show or set whether everyone but the owner must use SSO or a passkey

Make an OAuth app at the provider first and register the callback URL that
slip sso shows. Members sign in with a verified email they have in Slipway;
--join-domains (and, for GitHub, --join-orgs) let others join at their first
sign-in, as --join-role (viewer unless given), reaching --join-projects or
every project. oidc is any OpenID Connect provider, such as Authentik,
Keycloak, Okta, Entra ID or Zitadel: give its issuer URL. Passkeys are added
in the dashboard, under Settings.
`

type ssoProviderView struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	ClientID     string   `json:"client_id"`
	Issuer       string   `json:"issuer"`
	TrustEmail   bool     `json:"trust_email"`
	JoinDomains  []string `json:"join_domains"`
	JoinOrgs     []string `json:"join_orgs"`
	JoinRole     string   `json:"join_role"`
	JoinProjects []string `json:"join_projects"`
	CallbackURL  string   `json:"callback_url"`
}

func ssoCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "", "ls":
		var v struct {
			Providers  []ssoProviderView `json:"providers"`
			RequireSSO bool              `json:"require_sso"`
		}
		if err := c.do(http.MethodGet, "/api/v1/sso", nil, &v); err != nil {
			return err
		}
		if len(v.Providers) == 0 {
			fmt.Fprintln(stdout, "No single sign-on providers. Set one up with: slip sso set github --client-id ID --client-secret-stdin")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "PROVIDER\tCLIENT ID\tWHO MAY JOIN\tCALLBACK URL")
		for _, p := range v.Providers {
			join := strings.Join(append(append([]string{}, p.JoinDomains...), p.JoinOrgs...), ",")
			if join == "" {
				join = "members only"
			} else {
				reach := "all projects"
				if len(p.JoinProjects) > 0 {
					reach = strings.Join(p.JoinProjects, ",")
				}
				join += " as " + p.JoinRole + " (" + reach + ")"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.Name, p.ClientID, join, p.CallbackURL)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		if v.RequireSSO {
			fmt.Fprintln(stdout, "\nEveryone but the owner must sign in with single sign-on or a passkey.")
		}
		return nil
	case "set":
		fs := flag.NewFlagSet("sso set", flag.ContinueOnError)
		fs.SetOutput(stderr)
		fs.Usage = func() { fmt.Fprint(stderr, ssoUsage) }
		clientID := fs.String("client-id", "", "")
		secretStdin := fs.Bool("client-secret-stdin", false, "")
		issuer := fs.String("issuer", "", "")
		name := fs.String("name", "", "")
		trust := fs.Bool("trust-email", false, "")
		domains := fs.String("join-domains", "", "")
		orgs := fs.String("join-orgs", "", "")
		role := fs.String("join-role", "", "")
		projects := fs.String("join-projects", "", "")
		provider := ""
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			provider, args = args[0], args[1:]
		}
		if err := fs.Parse(args); err != nil {
			return err
		}
		if provider == "" && fs.NArg() == 1 {
			provider = fs.Arg(0)
		} else if fs.NArg() != 0 || provider == "" {
			return errors.New(ssoUsage)
		}
		secret := ""
		if *secretStdin {
			var err error
			if secret, err = readAPIToken("slip sso set " + provider + " --client-secret-stdin"); err != nil {
				return err
			}
		}
		var v ssoProviderView
		if err := c.do(http.MethodPut, "/api/v1/sso/"+url.PathEscape(provider), map[string]any{"client_id": *clientID,
			"client_secret": secret, "issuer": *issuer, "name": *name, "trust_email": *trust, "join_domains": splitProjects(*domains),
			"join_orgs": splitProjects(*orgs), "join_role": *role, "join_projects": splitProjects(*projects)}, &v); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s sign-in is set up. Its callback URL, to register at the provider:\n\n  %s\n", v.Name, v.CallbackURL)
		return nil
	case "rm":
		if len(args) != 1 {
			return errors.New(ssoUsage)
		}
		if err := c.do(http.MethodDelete, "/api/v1/sso/"+url.PathEscape(args[0]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed %s sign-in.\n", args[0])
		return nil
	case "require":
		var t struct {
			RequireSSO bool `json:"require_sso"`
		}
		switch {
		case len(args) == 0:
			if err := c.do(http.MethodGet, "/api/v1/team", nil, &t); err != nil {
				return err
			}
		case len(args) == 1 && (args[0] == "on" || args[0] == "off"):
			if err := c.do(http.MethodPut, "/api/v1/team", map[string]bool{"require_sso": args[0] == "on"}, &t); err != nil {
				return err
			}
		default:
			return errors.New(ssoUsage)
		}
		if t.RequireSSO {
			fmt.Fprintln(stdout, "Everyone but the owner must sign in with single sign-on or a passkey; their passwords do not work.")
		} else {
			fmt.Fprintln(stdout, "Members may sign in with a password, single sign-on or a passkey.")
		}
		return nil
	case "help":
		fmt.Fprint(stdout, ssoUsage)
		return nil
	}
	return errors.New(ssoUsage)
}
