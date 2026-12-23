package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"golang.org/x/term"
)

func getService(c *client, ref svcRef) (serviceView, error) {
	var svc serviceView
	err := c.do(http.MethodGet, ref.path(""), nil, &svc)
	return svc, err
}

const envUsage = `Usage: slip env [--project P] [--environment E] NAME
       slip env set [--secret] [--build | --build-only] [flags] NAME KEY=VALUE...
       slip env set --secret [flags] NAME KEY < value
       slip env unset [flags] NAME KEY...
       slip env scope [flags] NAME runtime|build|build-only KEY...

Shows or changes a service's variables. A value can refer to a variable of
another service in the same environment, as ${{db.PASSWORD}} or
${{db.SLIPWAY_PRIVATE_HOST}}; Slipway fills it in, and deploys the services
that refer to a variable again when it changes.

With shared as the NAME, these are the environment's shared variables, which
every service in it can refer to as ${{shared.KEY}}. Nothing gets one without
referring to it.

A secret is a variable whose value Slipway never shows, and never copies into
another environment or a preview. With --secret and one KEY without a value,
slip reads the value from standard input, so it stays out of your shell
history.

A service built from git or uploaded source can give its builds variables
too. With --build the variable reaches the build and the running container,
with --build-only the build alone; slip env scope changes it for variables
already set. A Dockerfile takes a plain variable as ARG NAME and a secret as
RUN --mount=type=secret,id=NAME; Railpack gets both as environment variables
of its build steps. A secret reaches no image layer or history, and is
masked in the build log. When a build variable changes, Slipway builds the
last commit again.

Every change keeps the rest of the service and deploys it, health-checked.

Flags:
`

func envCommand(c *client, args []string, stdout, stderr io.Writer) error {
	sub := ""
	if len(args) > 0 && (args[0] == "set" || args[0] == "unset" || args[0] == "scope") {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, envUsage)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	secret := fs.Bool("secret", false, "with set, set secrets instead of plain variables")
	detach := fs.Bool("detach", false, "return at once instead of waiting for the deploy")
	build := fs.Bool("build", false, "with set, give the variables to the builds too")
	buildOnly := fs.Bool("build-only", false, "with set, give the variables to the builds and not the container")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || (sub == "" && fs.NArg() != 1) || (sub != "" && fs.NArg() < 2) || (sub == "scope" && fs.NArg() < 3) {
		fs.Usage()
		return errors.New("env needs a service name, and with set, unset or scope what to change")
	}
	if *secret && sub != "set" {
		return errors.New("--secret goes with slip env set")
	}
	if (*build || *buildOnly) && sub != "set" {
		return errors.New("--build and --build-only go with slip env set; slip env scope changes a variable already set")
	}
	if *build && *buildOnly {
		return errors.New("give --build or --build-only, not both")
	}
	ref := scope.ref(fs.Arg(0))
	svc, err := getService(c, ref)
	// The environment's shared variables, unless a service has the name.
	shared := ref.name == "shared" && err != nil
	if shared {
		var v sharedView
		if err = c.do(http.MethodGet, ref.sharedPath(), nil, &v); err == nil {
			svc.Spec.Env, svc.SecretKeys = v.Env, v.SecretKeys
		}
	}
	if err != nil {
		return err
	}
	if shared && (sub == "scope" || *build || *buildOnly) {
		return errors.New("shared variables have no scope: mark the service's own variable that refers to one")
	}
	env := map[string]string{}
	for k, v := range svc.Spec.Env {
		env[k] = v
	}
	secrets := map[string]bool{}
	for _, k := range svc.SecretKeys {
		secrets[k] = true
	}
	if sub == "" {
		keys := make([]string, 0, len(env)+len(secrets))
		for k := range env {
			keys = append(keys, k)
		}
		for k := range secrets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			fmt.Fprintf(stdout, "%s has no variables. Set one with: slip env set%s %s KEY=VALUE\n", ref, ref.flags(), ref.name)
		}
		for _, k := range keys {
			note := map[string]string{"build": " (build and runtime)", "build-only": " (build only)"}[svc.BuildVars[k]]
			if secrets[k] {
				fmt.Fprintf(stdout, "%s=******** (secret)%s\n", k, note)
			} else {
				fmt.Fprintf(stdout, "%s=%s%s\n", k, env[k], note)
			}
		}
		return nil
	}

	body := map[string]any{}
	scopes := map[string]string{}
	mark := func(name string) {
		switch {
		case *build:
			scopes[name] = "build"
		case *buildOnly:
			scopes[name] = "build-only"
		}
	}
	switch {
	case sub == "scope":
		to := fs.Arg(1)
		if to != "runtime" && to != "build" && to != "build-only" {
			return fmt.Errorf("%q: want runtime, build or build-only", to)
		}
		for _, k := range fs.Args()[2:] {
			if !secrets[k] && !hasEnv(env, k) {
				return fmt.Errorf("%s has no variable %s", ref, k)
			}
			scopes[k] = to
		}
	case sub == "set" && *secret:
		change := map[string]*string{}
		pairs := fs.Args()[1:]
		if len(pairs) == 1 && !strings.Contains(pairs[0], "=") {
			value, err := readSecret()
			if err != nil {
				return err
			}
			change[pairs[0]] = &value
		} else {
			for _, a := range pairs {
				k, v, ok := strings.Cut(a, "=")
				if !ok || k == "" {
					return fmt.Errorf("%q: want KEY=VALUE, or one KEY with the value on standard input", a)
				}
				change[k] = &v
			}
		}
		body["secrets"] = change
		for k := range change {
			mark(k)
		}
		// A plain variable of the same name becomes the secret, in the same
		// deploy, so references to it never break.
		moved := false
		for k := range change {
			if _, ok := env[k]; ok {
				delete(env, k)
				moved = true
				fmt.Fprintf(stdout, "%s was a plain variable; it is now a secret.\n", k)
			}
		}
		if moved {
			body["env"] = env
		}
	case sub == "set":
		for _, a := range fs.Args()[1:] {
			k, v, ok := strings.Cut(a, "=")
			if !ok || k == "" {
				return fmt.Errorf("%q: want KEY=VALUE", a)
			}
			if secrets[k] {
				return fmt.Errorf("%s is a secret of %s; change it with slip env set --secret", k, ref)
			}
			env[k] = v
			mark(k)
		}
		body["env"] = env
	default: // unset
		removed := map[string]*string{}
		for _, a := range fs.Args()[1:] {
			switch {
			case secrets[a]:
				removed[a] = nil
			case hasEnv(env, a):
				delete(env, a)
				body["env"] = env
			default:
				return fmt.Errorf("%s has no variable %s", ref, a)
			}
		}
		if len(removed) > 0 {
			body["secrets"] = removed
		}
	}
	if len(scopes) > 0 {
		body["build"] = scopes
	}
	if shared {
		var v sharedView
		if err := c.do(http.MethodPut, ref.sharedPath(), body, &v); err != nil {
			return err
		}
		printNotes(stdout, v.Notes)
		used := map[string]bool{}
		for _, names := range v.UsedBy {
			for _, n := range names {
				used[n] = true
			}
		}
		if len(used) == 0 {
			fmt.Fprintf(stdout, "Saved. Use one with: slip env set%s NAME KEY='${{shared.KEY}}'\n", ref.flags())
			return nil
		}
		fmt.Fprintf(stdout, "Saved. Services that use what changed deploy now; see slip ps%s\n", ref.flags())
		return nil
	}
	var out serviceView
	if err := c.do(http.MethodPut, ref.path("/env"), body, &out); err != nil {
		return err
	}
	printNotes(stdout, out.Notes)
	if out.Git != nil && out.Build.Number > svc.Build.Number {
		fmt.Fprintf(stdout, "Its build variables changed: building %s again.\n", ref)
		return reportBuild(c, out, !*detach, waitTimeout(out.Spec)+defaultBuildWait, stdout)
	}
	return reportDeploy(c, out, !*detach, waitTimeout(out.Spec), stdout)
}

// sharedView is an environment's shared variables, as slipd reports them.
type sharedView struct {
	Env        map[string]string   `json:"env"`
	SecretKeys []string            `json:"secret_keys"`
	UsedBy     map[string][]string `json:"used_by"`
	Notes      []string            `json:"notes"`
}

func (r svcRef) sharedPath() string {
	p := "/api/v1/projects/" + url.PathEscape(r.project) + "/shared"
	if !r.production() {
		p += "?environment=" + url.QueryEscape(r.env)
	}
	return p
}

func hasEnv(env map[string]string, k string) bool {
	_, ok := env[k]
	return ok
}

// readSecret reads a secret's value from standard input, without the line
// break at its end.
func readSecret() (string, error) {
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return "", err
	}
	value := strings.TrimRight(string(raw), "\r\n")
	if value == "" {
		return "", errors.New("--secret: give the value on standard input, such as: echo $PASSWORD | slip env set --secret db PASSWORD")
	}
	return value, nil
}

func redeployService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("redeploy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip redeploy [--project P] [--environment E] [--detach] NAME

Deploys a service's current spec again, with fresh containers: a restart that
waits for the health check like any deploy. A service built from git runs its
current image again; slip deploy builds it anew.

A server uses the copy of an image it has. With --newest, Slipway first looks
up which version the service's image names now, and deploys that one.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	detach := fs.Bool("detach", false, "return at once instead of waiting for the deploy")
	newest := fs.Bool("newest", false, "get the newest version of its image first")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("redeploy needs exactly one service name")
	}
	var svc serviceView
	var body any
	if *newest {
		body = map[string]bool{"newest": true}
	}
	if err := c.do(http.MethodPost, scope.ref(fs.Arg(0)).path("/redeploy"), body, &svc); err != nil {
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
