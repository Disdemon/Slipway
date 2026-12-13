package main

import (
	"crypto/rand"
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

const membersUsage = `usage:
  slip members                                  List members, their roles and projects
  slip members add [--role R] [--projects P,Q] [--sso] EMAIL
                                                Add a member with a temporary password, printed once,
                                                or with --sso none: they sign in with single sign-on
  slip members set --role R [--projects P,Q | --all-projects] EMAIL
                                                Change a member's role or the projects they reach
  slip members password EMAIL                   Give a member a new temporary password
  slip members reset-2fa EMAIL                  Turn off a member's two-factor sign-in and remove their passkeys
  slip members rm EMAIL                         Remove a member
  slip members require-2fa [on|off]             Show or set whether everyone needs two-factor sign-in

Roles: admin (servers, members, settings), developer (ships apps) and viewer
(looks). Admins manage Developers and Viewers; only the owner manages Admins.
Without --projects a Developer or Viewer reaches every project.
A temporary password must be changed at the member's first sign-in, in the
dashboard.
`

type member struct {
	ID                 string     `json:"id"`
	Email              string     `json:"email"`
	Role               string     `json:"role"`
	TOTP               bool       `json:"totp"`
	Passkeys           int        `json:"passkeys"`
	SSO                []string   `json:"sso"`
	MustChangePassword bool       `json:"must_change_password"`
	AllProjects        bool       `json:"all_projects"`
	Projects           []string   `json:"projects"`
	LastSeenAt         *time.Time `json:"last_seen_at"`
}

// temporaryPassword is a password to hand to a member, such as
// k7qx-m3rt-zp9a-w2hd.
func temporaryPassword() string {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	out := make([]byte, 0, 19)
	for i, c := range b {
		if i > 0 && i%4 == 0 {
			out = append(out, '-')
		}
		out = append(out, alphabet[int(c)%len(alphabet)])
	}
	return string(out)
}

func splitProjects(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// membersCommand manages the team: slip members.
func membersCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	list := func() ([]member, error) {
		var v struct {
			Members []member `json:"members"`
		}
		err := c.do(http.MethodGet, "/api/v1/members", nil, &v)
		return v.Members, err
	}
	find := func(email string) (member, error) {
		ms, err := list()
		if err != nil {
			return member{}, err
		}
		for _, m := range ms {
			if strings.EqualFold(m.Email, email) {
				return m, nil
			}
		}
		return member{}, fmt.Errorf("no member has the email %s", email)
	}
	path := func(m member, suffix string) string { return "/api/v1/members/" + url.PathEscape(m.ID) + suffix }
	handOver := func(email, password string) {
		fmt.Fprintf(stdout, "Give %s this temporary password; it is not shown again:\n\n  %s\n\n", email, password)
		fmt.Fprintln(stdout, "They choose their own when they first sign in to the dashboard.")
	}

	fs := flag.NewFlagSet("members "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, membersUsage) }
	role := fs.String("role", "", "")
	projects := fs.String("projects", "", "")
	all := fs.Bool("all-projects", false, "")
	ssoOnly := fs.Bool("sso", false, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	args = fs.Args()
	one := func() (string, error) {
		if len(args) != 1 {
			return "", errors.New(membersUsage)
		}
		return args[0], nil
	}

	switch sub {
	case "", "ls":
		if len(args) != 0 {
			return errors.New(membersUsage)
		}
		ms, err := list()
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "EMAIL\tROLE\tPROJECTS\tTWO-FACTOR\tSSO\tLAST SEEN")
		for _, m := range ms {
			reach := "all"
			if !m.AllProjects {
				reach = strings.Join(m.Projects, ",")
			}
			var factors []string
			if m.TOTP {
				factors = append(factors, "app")
			}
			if m.Passkeys > 0 {
				factors = append(factors, fmt.Sprintf("%d passkey%s", m.Passkeys, map[bool]string{true: "s"}[m.Passkeys > 1]))
			}
			tfa := strings.Join(factors, ", ")
			if tfa == "" {
				tfa = "off"
			}
			sso := strings.Join(m.SSO, ",")
			if sso == "" {
				sso = "-"
			}
			seen := "never"
			if m.MustChangePassword {
				seen = "temporary password"
			} else if m.LastSeenAt != nil {
				seen = ago(time.Since(*m.LastSeenAt))
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", m.Email, m.Role, reach, tfa, sso, seen)
		}
		return tw.Flush()
	case "help":
		fmt.Fprint(stdout, membersUsage)
		return nil
	case "add":
		email, err := one()
		if err != nil {
			return err
		}
		if *role == "" {
			*role = "developer"
		}
		ps := splitProjects(*projects)
		password := temporaryPassword()
		if *ssoOnly {
			password = ""
		}
		var m member
		if err := c.do(http.MethodPost, "/api/v1/members", map[string]any{"email": email, "password": password, "role": *role,
			"all_projects": len(ps) == 0, "projects": ps}, &m); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Added %s as %s.\n", m.Email, m.Role)
		if password == "" {
			fmt.Fprintln(stdout, "They sign in with single sign-on, with an account that has this email.")
			return nil
		}
		handOver(m.Email, password)
		return nil
	case "set":
		email, err := one()
		if err != nil {
			return err
		}
		m, err := find(email)
		if err != nil {
			return err
		}
		if *role == "" {
			*role = m.Role
		}
		ps, allP := m.Projects, m.AllProjects
		switch {
		case *all && *projects != "":
			return errors.New("give --projects or --all-projects, not both")
		case *all:
			ps, allP = []string{}, true
		case *projects != "":
			ps, allP = splitProjects(*projects), false
		}
		if err := c.do(http.MethodPut, path(m, ""), map[string]any{"role": *role, "all_projects": allP, "projects": ps}, &m); err != nil {
			return err
		}
		reach := "every project"
		if !m.AllProjects {
			reach = strings.Join(m.Projects, ", ")
		}
		fmt.Fprintf(stdout, "%s is now %s, in %s.\n", m.Email, m.Role, reach)
		return nil
	case "password":
		email, err := one()
		if err != nil {
			return err
		}
		m, err := find(email)
		if err != nil {
			return err
		}
		password := temporaryPassword()
		if err := c.do(http.MethodPost, path(m, "/password"), map[string]string{"password": password}, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s is signed out everywhere and their API tokens are revoked.\n", m.Email)
		handOver(m.Email, password)
		return nil
	case "reset-2fa":
		email, err := one()
		if err != nil {
			return err
		}
		m, err := find(email)
		if err != nil {
			return err
		}
		if err := c.do(http.MethodDelete, path(m, "/totp"), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Two-factor sign-in is off for %s; they can set it up again in Settings.\n", m.Email)
		return nil
	case "rm":
		email, err := one()
		if err != nil {
			return err
		}
		m, err := find(email)
		if err != nil {
			return err
		}
		if err := c.do(http.MethodDelete, path(m, ""), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed %s.\n", m.Email)
		return nil
	case "require-2fa":
		var t struct {
			RequireTOTP bool `json:"require_totp"`
		}
		switch {
		case len(args) == 0:
			if err := c.do(http.MethodGet, "/api/v1/team", nil, &t); err != nil {
				return err
			}
		case len(args) == 1 && (args[0] == "on" || args[0] == "off"):
			if err := c.do(http.MethodPut, "/api/v1/team", map[string]bool{"require_totp": args[0] == "on"}, &t); err != nil {
				return err
			}
		default:
			return errors.New(membersUsage)
		}
		if t.RequireTOTP {
			fmt.Fprintln(stdout, "Everyone must use two-factor sign-in.")
		} else {
			fmt.Fprintln(stdout, "Two-factor sign-in is each member's choice.")
		}
		return nil
	}
	return fmt.Errorf("unknown members command %q\n\n%s", sub, membersUsage)
}

// ago says roughly how long ago something was: 5m ago, 3h ago, 2d ago.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}
