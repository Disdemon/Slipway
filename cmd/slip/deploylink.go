package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// deployLink shows, makes or deletes a service's deploy link.
func deployLink(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("deploy-link", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip deploy-link [--project P] [--environment E] [--new | --delete] NAME

Shows a service's deploy link, and makes one if it has none. A POST request to
it deploys the service: the newest commit of its branch, or the newest version
of its image. Add ?tag=TAG to deploy another tag of the same image.

Whoever has the link can deploy the service, so keep it like a password.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	fresh := fs.Bool("new", false, "make a new link; the one it had stops working")
	remove := fs.Bool("delete", false, "delete the link")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *fresh && *remove {
		fs.Usage()
		return errors.New("deploy-link needs exactly one service name, and at most one of --new and --delete")
	}
	name := fs.Arg(0)
	path := scope.ref(name).path("/deploy-link")
	if *remove {
		if err := c.do(http.MethodDelete, path, nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s has no deploy link any more.\n", name)
		return nil
	}
	var l struct {
		URL    string     `json:"url"`
		Path   string     `json:"path"`
		UsedAt *time.Time `json:"used_at"`
	}
	if !*fresh {
		if err := c.do(http.MethodGet, path, nil, &l); err != nil {
			return err
		}
	}
	if l.Path == "" {
		if err := c.do(http.MethodPost, path, nil, &l); err != nil {
			return err
		}
	}
	if l.URL == "" {
		l.URL = strings.TrimRight(c.base, "/") + l.Path
	}
	fmt.Fprintf(stdout, "Deploy %s with:\n\n  curl -X POST \"%s\"\n\n", name, l.URL)
	if l.UsedAt != nil {
		fmt.Fprintf(stdout, "Last used %s.\n", l.UsedAt.Local().Format(time.DateTime))
	}
	return nil
}
