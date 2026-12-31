package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Looking after a database: its passwords, look-only logins, version and
// connection pool. See docs/adr/0119-database-care.md.

type upgradeView struct {
	Practice   bool       `json:"practice"`
	From       string     `json:"from"`
	To         string     `json:"to"`
	Status     string     `json:"status"`
	Message    string     `json:"message"`
	Objects    int64      `json:"objects"`
	Rows       int64      `json:"rows"`
	CopyingAt  *time.Time `json:"copying_at"`
	CopiedAt   *time.Time `json:"copied_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Cleanup    string     `json:"cleanup"`
}

const dbCareUsage = `Usage: slip db password [--yes] NAME
       slip db login add NAME WHO
       slip db login rm NAME LOGIN
       slip db login ls NAME
       slip db upgrade [--to VERSION] [--move] [--detach] NAME
       slip db upgrade status|cancel|back|clean [--yes] NAME
       slip db pool on NAME [APP...]
       slip db pool off|status NAME

password gives the database new passwords, inside it and in its variables. The
database and the services that take the password from its variables start
again.

login add makes a login that can look at all the data and change nothing. Its
password is shown once.

upgrade lists the newer versions, or with --to practises the move to one: the
data is copied into the newer version and thrown away again, while everything
goes on. With --move it moves. The database takes no writes while its data is
copied, and the old data stays until you delete it with clean. back returns to
the older version with the data as it was before the move.

pool on puts PgBouncer in front of a PostgreSQL database, which shares a few
connections among many. The apps you name connect through it from then on.

Each takes --project and --environment. Flags:
`

func dbCare(c *client, args []string, stdout, stderr io.Writer) error {
	what, do := args[0], ""
	args = args[1:]
	subs := map[string][]string{"login": {"add", "rm", "ls"}, "upgrade": {"status", "cancel", "back", "clean"}, "pool": {"on", "off", "status"}}[what]
	if len(args) > 0 && slices.Contains(subs, args[0]) {
		do, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("db "+what, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, dbCareUsage)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	yes, move, detach, to := new(bool), new(bool), new(bool), new(string)
	switch {
	case what == "password", do == "back", do == "clean":
		yes = fs.Bool("yes", false, "do it, rather than only say what it does")
	case what == "upgrade" && do == "":
		to = fs.String("to", "", "version to move to, such as 18")
		move = fs.Bool("move", false, "move, rather than practise it")
		detach = fs.Bool("detach", false, "do not wait until it is done")
	case what != "upgrade" && do == "":
		fs.Usage()
		return fmt.Errorf("db %s needs %s", what, strings.Join(subs, ", "))
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	want := 1
	if what == "login" && do != "ls" {
		want = 2
	}
	if fs.NArg() < want || fs.NArg() > want && do != "on" {
		fs.Usage()
		return fmt.Errorf("db %s takes %d name(s)", strings.TrimSpace(what+" "+do), want)
	}
	ref := scope.ref(fs.Arg(0))
	switch what {
	case "password":
		return dbPassword(c, ref, *yes, stdout)
	case "login":
		return dbLogin(c, ref, do, fs.Arg(1), stdout)
	case "pool":
		return dbPool(c, ref, do, fs.Args()[1:], stdout)
	}
	return dbUpgrade(c, ref, do, *to, *move, *detach, *yes, stdout)
}

func dbPassword(c *client, ref svcRef, yes bool, stdout io.Writer) error {
	var use struct {
		Services []string `json:"services"`
		Typed    []string `json:"typed"`
	}
	if err := c.do(http.MethodGet, ref.path("/password"), nil, &use); err != nil {
		return err
	}
	if len(use.Typed) > 0 {
		fmt.Fprintf(stdout, "The password is typed into %s. Give them ${{%s.…}} variables instead, or the new one afterwards: they cannot connect until then.\n",
			strings.Join(use.Typed, ", "), ref.name)
	}
	if !yes {
		fmt.Fprintf(stdout, "%s starts again with a new password%s.\n", ref, alsoStart(use.Services))
		return errors.New("add --yes to change it")
	}
	if err := c.do(http.MethodPost, ref.path("/password"), nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s has a new password, and starts again%s.\n", ref, alsoStart(use.Services))
	return nil
}

func alsoStart(services []string) string {
	if len(services) == 0 {
		return ""
	}
	return ", and so do " + strings.Join(services, ", ")
}

func dbLogin(c *client, ref svcRef, do, who string, stdout io.Writer) error {
	switch do {
	case "add":
		var made struct {
			Name      string `json:"name"`
			URL       string `json:"url"`
			PublicURL string `json:"public_url"`
		}
		if err := c.do(http.MethodPost, ref.path("/logins"), map[string]string{"who": who}, &made); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Made the login %s, which can look and change nothing. Copy its address now, it is not shown again:\n  %s\n", made.Name, made.URL)
		if made.PublicURL != "" {
			fmt.Fprintf(stdout, "From outside:\n  %s\n", made.PublicURL)
		}
		return nil
	case "rm":
		p := svcRef{project: ref.project, env: ref.env, name: ref.name}.path("/logins/" + url.PathEscape(who))
		if err := c.do(http.MethodDelete, p, nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed the login %s.\n", who)
		return nil
	}
	var out struct {
		Logins []struct {
			Name     string `json:"name"`
			LookOnly bool   `json:"look_only"`
		} `json:"logins"`
		Cannot string `json:"cannot"`
	}
	if err := c.do(http.MethodGet, ref.path("/logins"), nil, &out); err != nil {
		return err
	}
	for _, l := range out.Logins {
		kind := "made by hand"
		if l.LookOnly {
			kind = "look only"
		}
		fmt.Fprintf(stdout, "%s  (%s)\n", l.Name, kind)
	}
	switch {
	case out.Cannot != "":
		fmt.Fprintln(stdout, out.Cannot)
	case len(out.Logins) == 0:
		fmt.Fprintf(stdout, "Only the app signs in to %s. Make a look-only login with: slip db login add%s %s WHO\n", ref, ref.flags(), ref.name)
	}
	return nil
}

func dbPool(c *client, ref svcRef, do string, apps []string, stdout io.Writer) error {
	var out struct {
		Pool     string   `json:"pool"`
		On       bool     `json:"on"`
		Switched []string `json:"switched"`
		Apps     []struct {
			Name   string `json:"name"`
			Pooled bool   `json:"pooled"`
			Waits  bool   `json:"waits"`
		} `json:"apps"`
	}
	switch do {
	case "on":
		if err := c.do(http.MethodPut, ref.path("/pool"), map[string][]string{"apps": nonNil(apps)}, &out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "The connection pool of %s is the service %s.\n", ref, out.Pool)
		if len(out.Switched) > 0 {
			fmt.Fprintf(stdout, "These connect through it now: %s\n", strings.Join(out.Switched, ", "))
		} else if len(apps) == 0 {
			fmt.Fprintf(stdout, "Have apps use it with: slip db pool on%s %s APP...\n", ref.flags(), ref.name)
		}
		return nil
	case "off":
		if err := c.do(http.MethodDelete, ref.path("/pool"), nil, &out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Removed the connection pool of %s.\n", ref)
		if len(out.Switched) > 0 {
			fmt.Fprintf(stdout, "These connect to the database itself again: %s\n", strings.Join(out.Switched, ", "))
		}
		return nil
	}
	if err := c.do(http.MethodGet, ref.path("/pool"), nil, &out); err != nil {
		return err
	}
	if !out.On {
		fmt.Fprintf(stdout, "%s has no connection pool.\n", ref)
	} else {
		fmt.Fprintf(stdout, "The connection pool of %s is the service %s.\n", ref, out.Pool)
	}
	for _, a := range out.Apps {
		how := "straight to the database"
		if a.Pooled {
			how = "through the pool"
		} else if a.Waits {
			how = "through the pool once its changes are deployed"
		}
		fmt.Fprintf(stdout, "  %s connects %s\n", a.Name, how)
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// upgradePoll is how often slip db upgrade looks how far it is.
var upgradePoll = 2 * time.Second

func dbUpgrade(c *client, ref svcRef, do, to string, move, detach, yes bool, stdout io.Writer) error {
	var svc serviceView
	switch do {
	case "status":
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		if len(svc.Upgrades) == 0 {
			fmt.Fprintf(stdout, "%s was not moved to a newer version yet.\n", ref)
			return nil
		}
		fmt.Fprintln(stdout, upgradeSays(svc.Upgrades[len(svc.Upgrades)-1]))
		return nil
	case "cancel":
		if err := c.do(http.MethodDelete, ref.path("/upgrade"), nil, &svc); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Cancelled. %s goes on as it was.\n", ref)
		return nil
	case "back":
		if !yes {
			return errors.New("this brings back the data as it was before the move: what was written since is not in it. Add --yes to go back")
		}
		if err := c.do(http.MethodPost, ref.path("/upgrade/back"), nil, &svc); err != nil {
			return err
		}
		return watchUpgrade(c, ref, true, stdout)
	case "clean":
		if !yes {
			return errors.New("this deletes the data that the move left behind, so that there is no way back to the other version. Add --yes to delete it")
		}
		if err := c.do(http.MethodDelete, ref.path("/upgrade/left"), nil, &svc); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "The older data is being deleted.")
		return nil
	}
	if to == "" {
		if move {
			return errors.New("say which version to move to with --to")
		}
		var out struct {
			Versions  []string `json:"versions"`
			Cannot    string   `json:"cannot"`
			Practised []string `json:"practised"`
		}
		if err := c.do(http.MethodGet, ref.path("/upgrade"), nil, &out); err != nil {
			return err
		}
		if out.Cannot != "" {
			fmt.Fprintln(stdout, out.Cannot)
			return nil
		}
		if len(out.Versions) == 0 {
			fmt.Fprintln(stdout, "No newer version was found on Docker Hub.")
			return nil
		}
		for _, v := range out.Versions {
			if slices.Contains(out.Practised, v) {
				v += "  (practised)"
			}
			fmt.Fprintln(stdout, v)
		}
		fmt.Fprintf(stdout, "Practise the move with: slip db upgrade%s --to %s %s\n", ref.flags(), out.Versions[0], ref.name)
		return nil
	}
	if err := c.do(http.MethodPost, ref.path("/upgrade"), map[string]any{"to": to, "practice": !move}, &svc); err != nil {
		return err
	}
	if detach {
		fmt.Fprintf(stdout, "Started. See how far it is with: slip db upgrade status%s %s\n", ref.flags(), ref.name)
		return nil
	}
	return watchUpgrade(c, ref, move, stdout)
}

// watchUpgrade follows the newest upgrade; with moves, the newest that is no
// practice.
func watchUpgrade(c *client, ref svcRef, moves bool, stdout io.Writer) error {
	said := ""
	for {
		var svc serviceView
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		if moves {
			svc.Upgrades = slices.DeleteFunc(svc.Upgrades, func(u upgradeView) bool { return u.Practice })
		}
		if len(svc.Upgrades) == 0 {
			return errors.New("there is no move to another version any more")
		}
		u := svc.Upgrades[len(svc.Upgrades)-1]
		if s := upgradeSays(u); s != said {
			said = s
			if u.Status == "failed" {
				return errors.New(s)
			}
			fmt.Fprintln(stdout, s)
		}
		switch u.Status {
		case "succeeded", "returned", "failed":
			if u.Practice {
				fmt.Fprintf(stdout, "Move it with: slip db upgrade%s --to %s --move %s\n", ref.flags(), u.To, ref.name)
			}
			return nil
		}
		time.Sleep(upgradePoll)
	}
}

func upgradeSays(u upgradeView) string {
	took := ""
	if u.CopyingAt != nil && u.CopiedAt != nil {
		took = max(u.CopiedAt.Sub(*u.CopyingAt), time.Second).Round(time.Second).String()
	}
	switch u.Status {
	case "starting":
		return "Version " + u.To + " starts beside the database, which runs as before."
	case "copying":
		if u.Practice {
			return "The data is copied into version " + u.To + ". The database runs as before."
		}
		return "The data is copied into version " + u.To + ". The database can be read, but takes no writes."
	case "switching":
		return "All the data is there. The database starts again on version " + u.To + "."
	case "undoing":
		return "It did not work, and is being undone: " + u.Message
	case "returning":
		return "The database goes back to version " + u.From + "."
	case "returned":
		return "The database runs version " + u.From + " again, with the data as it was before the move."
	case "failed":
		if u.Practice {
			return "the practice did not work, and changed nothing: " + u.Message
		}
		return "the move did not work, and the database runs version " + u.From + " as before: " + u.Message
	}
	if u.Practice {
		return fmt.Sprintf("The practice worked: copying took %s. During the move, the database takes no writes for about that long.", took)
	}
	s := fmt.Sprintf("The database runs version %s. It took no writes for about %s.", u.To, took)
	if u.Cleanup == "kept" {
		s += " Its older data is still there: go back to it with slip db upgrade back, or delete it with slip db upgrade clean."
	}
	return s
}
