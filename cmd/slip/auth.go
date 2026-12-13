package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"
)

// config is what slip login saves: the server and a token for it.
type config struct {
	Server string `json:"server"`
	Token  string `json:"token,omitempty"`
	Email  string `json:"email,omitempty"`
}

// configPath is where slip keeps its config; tests replace it.
var configPath = func() string {
	if p := os.Getenv("SLIP_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "slipway", "slip.json")
}

func loadConfig() config {
	var cfg config
	p := configPath()
	if p == "" {
		return cfg
	}
	raw, err := os.ReadFile(p)
	if err == nil {
		_ = json.Unmarshal(raw, &cfg)
	}
	return cfg
}

func saveConfig(cfg config) error {
	p := configPath()
	if p == "" {
		return errors.New("cannot find a config directory for slip; set SLIP_CONFIG to a file path")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	// Write the new file next to the old one, then rename it into place.
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// passwordReader reads a password; tests replace it.
var passwordReader = func(prompt string, stderr io.Writer) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("no terminal to read a password from; use --password-stdin")
	}
	fmt.Fprint(stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(stderr)
	return string(b), err
}

func login(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip [--server URL] login [--email EMAIL] [--password-stdin] [--code CODE]
       slip [--server URL] login --token-stdin

Signs in to slipd and saves an API token for this computer, so the other
commands work. With two-factor sign-in on, it asks for the code from your
authenticator app (or a recovery code) after the password. If you sign in
with single sign-on or a passkey, make an API token in the dashboard, under
Settings, and save it with --token-stdin. A CI job can set SLIP_TOKEN to a
token from slip tokens create instead.

Flags:
`)
		fs.PrintDefaults()
	}
	email := fs.String("email", "", "your account's email address; asked for if not given")
	passwordStdin := fs.Bool("password-stdin", false, "read the password from standard input")
	code := fs.String("code", "", "the code from your authenticator app, or a recovery code; asked for when needed")
	tokenStdin := fs.Bool("token-stdin", false, "save an API token made in the dashboard, read from standard input")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return errors.New("login takes no arguments")
	}
	if *tokenStdin {
		tok, err := readAPIToken("slip login --token-stdin")
		if err != nil {
			return err
		}
		c.token = tok
		var who struct {
			User struct {
				Email string `json:"email"`
			} `json:"user"`
		}
		if err := c.do(http.MethodGet, "/api/v1/auth/session", nil, &who); err != nil {
			return fmt.Errorf("%s does not take that token: %w", c.base, err)
		}
		if err := saveConfig(config{Server: c.base, Token: tok, Email: who.User.Email}); err != nil {
			return fmt.Errorf("could not save the token: %w", err)
		}
		fmt.Fprintf(stdout, "Signed in to %s as %s. The token is saved in %s.\n", c.base, who.User.Email, configPath())
		return nil
	}

	var sess struct {
		SetupNeeded bool `json:"setup_needed"`
	}
	// The session route answers 401 when nobody is signed in; only its body matters.
	if err := c.doAnon(http.MethodGet, "/api/v1/auth/session", nil, &sess, true); err != nil {
		return err
	}
	if sess.SetupNeeded {
		return fmt.Errorf("%s has no account yet. Open %s in a browser and enter the setup code from slipd's log, "+
			"or run on the server: slipd admin create --email you@example.com", c.base, c.base)
	}

	in := bufio.NewReader(stdin)
	if *email == "" {
		fmt.Fprint(stderr, "Email: ")
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return errors.New("give --email")
		}
		*email = strings.TrimSpace(line)
	}
	var password string
	if *passwordStdin {
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return errors.New("--password-stdin: nothing on standard input")
		}
		password = strings.TrimRight(line, "\r\n")
	} else {
		var err error
		if password, err = passwordReader("Password: ", stderr); err != nil {
			return err
		}
	}

	host, _ := os.Hostname()
	if host == "" {
		host = "this computer"
	}
	var tok struct {
		Token string `json:"token"`
		ID    string `json:"id"`
	}
	body := map[string]string{"email": *email, "password": password, "name": "slip on " + host}
	if *code != "" {
		body["code"] = *code
	}
	err := c.doAnon(http.MethodPost, "/api/v1/auth/tokens", body, &tok, false)
	if errors.Is(err, errCodeRequired) && *code == "" {
		// The password was right: ask for the code, on the next line of
		// standard input when it is not a terminal.
		fmt.Fprint(stderr, "Code from your authenticator app (or a recovery code): ")
		line, rerr := in.ReadString('\n')
		if body["code"] = strings.TrimSpace(line); body["code"] == "" {
			if rerr != nil {
				fmt.Fprintln(stderr) // end the prompt's line
			}
			return errCodeRequired
		}
		err = c.doAnon(http.MethodPost, "/api/v1/auth/tokens", body, &tok, false)
	}
	if err != nil {
		return err
	}
	if err := saveConfig(config{Server: c.base, Token: tok.Token, Email: *email}); err != nil {
		return fmt.Errorf("signed in, but could not save the token: %w", err)
	}
	fmt.Fprintf(stdout, "Signed in to %s as %s. The token is saved in %s.\n", c.base, *email, configPath())
	return nil
}

func logout(c *client, stdout io.Writer) error {
	cfg := loadConfig()
	if c.token != "" {
		if err := c.do(http.MethodDelete, "/api/v1/tokens/current", nil, nil); err != nil {
			fmt.Fprintf(stdout, "Could not revoke the token on %s (%v); forgetting it here.\n", c.base, err)
		}
	}
	if cfg.Token != "" && cfg.Server == c.base {
		cfg.Token, cfg.Email = "", ""
		if err := saveConfig(cfg); err != nil {
			return err
		}
	}
	fmt.Fprintf(stdout, "Signed out of %s.\n", c.base)
	return nil
}

func tokensCommand(c *client, args []string, stdout io.Writer) error {
	switch {
	case len(args) == 0:
		var resp struct {
			Tokens []struct {
				ID         string     `json:"id"`
				Name       string     `json:"name"`
				Prefix     string     `json:"prefix"`
				CreatedAt  time.Time  `json:"created_at"`
				LastUsedAt *time.Time `json:"last_used_at"`
				Current    bool       `json:"current"`
				ReadOnly   bool       `json:"read_only"`
				Projects   []string   `json:"projects"`
				ExpiresAt  *time.Time `json:"expires_at"`
			} `json:"tokens"`
		}
		if err := c.do(http.MethodGet, "/api/v1/tokens", nil, &resp); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tTOKEN\tCAN\tPROJECTS\tEXPIRES\tCREATED\tLAST USED")
		for _, t := range resp.Tokens {
			used := "never"
			if t.LastUsedAt != nil {
				used = t.LastUsedAt.Local().Format(time.DateTime)
			}
			name := t.Name
			if t.Current {
				name += " (this one)"
			}
			can, projects, expires := "read+write", "all", "never"
			if t.ReadOnly {
				can = "read"
			}
			if len(t.Projects) > 0 {
				projects = strings.Join(t.Projects, ",")
			}
			if t.ExpiresAt != nil {
				expires = t.ExpiresAt.Local().Format(time.DateOnly)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s...\t%s\t%s\t%s\t%s\t%s\n", t.ID, name, t.Prefix, can, projects, expires, t.CreatedAt.Local().Format(time.DateTime), used)
		}
		return tw.Flush()
	case len(args) >= 2 && args[0] == "create":
		fs := flag.NewFlagSet("tokens create", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		readOnly := fs.Bool("read-only", false, "")
		var projects listFlag
		fs.Var(&projects, "project", "")
		expires := fs.String("expires", "", "")
		// The name may come before the flags or after them.
		name, rest := "", args[1:]
		if !strings.HasPrefix(rest[0], "-") {
			name, rest = rest[0], rest[1:]
		}
		if err := fs.Parse(rest); err != nil {
			return fmt.Errorf("%v\n%s", err, tokenCreateUsage)
		}
		if name == "" && fs.NArg() == 1 {
			name = fs.Arg(0)
		} else if fs.NArg() != 0 || name == "" {
			return errors.New(tokenCreateUsage)
		}
		days := 0
		if *expires != "" {
			n, err := strconv.Atoi(strings.TrimSuffix(*expires, "d"))
			if err != nil || n < 1 {
				return fmt.Errorf("--expires is a number of days, such as 30d")
			}
			days = n
		}
		var tok struct {
			Token string `json:"token"`
			ID    string `json:"id"`
		}
		body := map[string]any{"name": name, "read_only": *readOnly, "projects": []string(projects), "expires_in_days": days}
		if err := c.do(http.MethodPost, "/api/v1/tokens", body, &tok); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Created %s. It is shown only now:\n\n  %s\n\nUse it with: SLIP_TOKEN=<token> slip ...\n", tok.ID, tok.Token)
		return nil
	case len(args) == 2 && args[0] == "rm":
		if err := c.do(http.MethodDelete, "/api/v1/tokens/"+url.PathEscape(args[1]), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Revoked %s.\n", args[1])
		return nil
	default:
		return errors.New("usage: slip tokens | slip tokens create <name> [--read-only] [--project P]... [--expires 30d] | slip tokens rm <id>")
	}
}

const tokenCreateUsage = `usage: slip tokens create <name> [--read-only] [--project P]... [--expires DAYSd]
  --read-only   the token can look but not change anything, like a Viewer
  --project P   the token reaches only these projects, as a Developer at most (repeatable)
  --expires 30d the token stops working after this many days`

// listFlag collects a repeated flag.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }
