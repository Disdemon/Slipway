package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"golang.org/x/term"
)

func getService(c *client, project, name string) (serviceView, error) {
	var svc serviceView
	err := c.do(http.MethodGet, servicePath(project, name), nil, &svc)
	return svc, err
}

func envCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 && (args[0] == "set" || args[0] == "unset") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip env [--project P] NAME
       slip env set [--project P] [--detach] NAME KEY=VALUE...
       slip env unset [--project P] [--detach] NAME KEY...

Shows or changes a service's environment variables. A change keeps the rest
of the service and deploys it like any other, health-checked.

Flags:
`)
		fs.PrintDefaults()
	}
	project := fs.String("project", "default", "project the service belongs to")
	detach := fs.Bool("detach", false, "return at once instead of waiting for the deploy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || (sub == "" && fs.NArg() != 1) || (sub != "" && fs.NArg() < 2) {
		fs.Usage()
		return errors.New("env needs a service name, and with set or unset what to change")
	}
	name := fs.Arg(0)
	svc, err := getService(c, *project, name)
	if err != nil {
		return err
	}
	env := map[string]string{}
	for k, v := range svc.Spec.Env {
		env[k] = v
	}
	if sub == "" {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			fmt.Fprintf(stdout, "%s/%s has no environment variables. Set one with: slip env set %s KEY=VALUE\n", *project, name, name)
		}
		for _, k := range keys {
			fmt.Fprintf(stdout, "%s=%s\n", k, env[k])
		}
		return nil
	}
	for _, a := range fs.Args()[1:] {
		if sub == "set" {
			k, v, ok := strings.Cut(a, "=")
			if !ok || k == "" {
				return fmt.Errorf("%q: want KEY=VALUE", a)
			}
			env[k] = v
			continue
		}
		if _, ok := env[a]; !ok {
			return fmt.Errorf("%s/%s has no variable %s", *project, name, a)
		}
		delete(env, a)
	}
	var out serviceView
	if err := c.do(http.MethodPut, servicePath(*project, name)+"/env", map[string]any{"env": env}, &out); err != nil {
		return err
	}
	return reportDeploy(c, out, !*detach, waitTimeout(out.Spec), stdout)
}

func redeployService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("redeploy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip redeploy [--project P] [--detach] NAME

Deploys a service's current spec again, with fresh containers: a restart that
waits for the health check like any deploy. A service built from git runs its
current image again; slip deploy builds it anew.

Flags:
`)
		fs.PrintDefaults()
	}
	project := fs.String("project", "default", "project the service belongs to")
	detach := fs.Bool("detach", false, "return at once instead of waiting for the deploy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("redeploy needs exactly one service name")
	}
	var svc serviceView
	if err := c.do(http.MethodPost, servicePath(*project, fs.Arg(0))+"/redeploy", nil, &svc); err != nil {
		return err
	}
	return reportDeploy(c, svc, !*detach, waitTimeout(svc.Spec), stdout)
}

// watchServices prints the services, then prints them again whenever slipd
// says something changed, until the stream ends.
func watchServices(c *client, path string, stdout io.Writer) error {
	f, isFile := stdout.(*os.File)
	tty := isFile && term.IsTerminal(int(f.Fd()))
	render := func() error {
		var buf bytes.Buffer
		if err := printServices(c, path, &buf); err != nil {
			return err
		}
		if tty {
			// Clear the screen and draw at the top.
			fmt.Fprint(stdout, "\x1b[H\x1b[2J")
		} else {
			fmt.Fprintln(stdout)
		}
		fmt.Fprintf(stdout, "%s  (updates live; Ctrl+C to stop)\n\n", time.Now().Format(time.TimeOnly))
		_, err := stdout.Write(buf.Bytes())
		return err
	}
	if err := render(); err != nil {
		return err
	}
	for {
		err := c.stream("/api/v1/events", func(event string) error {
			if event == "change" {
				return render()
			}
			return nil
		})
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		// The stream ended, perhaps because slipd restarted: try again.
		time.Sleep(3 * time.Second)
		if err := render(); err != nil {
			return err
		}
	}
}

// stream follows a server-sent events stream and calls on for each batch of
// events, at most every quiet period.
func (c *client) stream(path string, on func(event string) error) error {
	req, err := http.NewRequest(http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	// No timeout: the stream stays open.
	resp, err := (&http.Client{Transport: c.http.Transport}).Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach slipd at %s: %w", c.base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return c.apiError(resp)
	}
	events := make(chan string)
	errc := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if name, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				events <- name
			}
		}
		if err := sc.Err(); err != nil {
			errc <- err
			return
		}
		errc <- io.EOF
	}()
	// Changes come in bursts; draw once a burst settles.
	var pending *time.Timer
	var fire <-chan time.Time
	for {
		select {
		case name := <-events:
			if name != "change" {
				continue
			}
			if pending == nil {
				pending = time.NewTimer(300 * time.Millisecond)
				fire = pending.C
			}
		case <-fire:
			pending, fire = nil, nil
			if err := on("change"); err != nil {
				return err
			}
		case err := <-errc:
			return err
		}
	}
}
