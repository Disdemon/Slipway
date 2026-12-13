package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
)

// watchPaths shows or sets the paths a push must change to build a service.
// See docs/adr/0050-watch-paths.md.
func watchPaths(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("watch-paths", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip watch-paths [--project P] [--environment E] NAME [GLOB...]
       slip watch-paths [--project P] [--environment E] --clear NAME

With no GLOB, shows the paths a service built from git watches. With some,
replaces them: a push then builds the service only when it changes a
matching file. Paths are relative to the repository's root; * stays within a
directory, ** crosses them, and !GLOB ignores what it matches. Quote them so
the shell leaves them alone:

  slip watch-paths api 'services/api/**' 'go.mod' '!**/*.md'

Nothing is built until the next push.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	clear := fs.Bool("clear", false, "watch everything: build on every push")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || (*clear && fs.NArg() > 1) {
		fs.Usage()
		return errors.New("watch-paths needs a service name, and --clear takes no paths")
	}
	ref, watch := scope.ref(fs.Arg(0)), fs.Args()[1:]
	var svc serviceView
	if len(watch) == 0 && !*clear {
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		if svc.Git == nil {
			return fmt.Errorf("%s is not built from git", ref)
		}
	} else {
		body := map[string][]string{"watch": watch}
		if err := c.do(http.MethodPut, ref.path("/watch"), body, &svc); err != nil {
			return err
		}
	}
	if svc.Git == nil || len(svc.Git.Watch) == 0 {
		fmt.Fprintf(stdout, "%s is built on every push to its branch.\n", ref)
		return nil
	}
	fmt.Fprintf(stdout, "%s is built when a push changes:\n", ref)
	for _, p := range svc.Git.Watch {
		fmt.Fprintf(stdout, "  %s\n", p)
	}
	return nil
}
