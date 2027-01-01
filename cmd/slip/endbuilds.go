package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Ending builds that do not end. See docs/adr/0128-ending-builds.md.

// cancelBuild ends a build of a service: the one given, or the one under way.
func cancelBuild(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("builds cancel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip builds cancel [--project P] [--environment E] NAME [NUMBER]

Ends a build that waits or runs: the newest one, or the one with the number
given. Nothing is deployed, and the service keeps running what it ran.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		fs.Usage()
		return errors.New("builds cancel needs a service name, and optionally the number of a build")
	}
	ref := scope.ref(fs.Arg(0))
	number := 0
	if fs.NArg() == 2 {
		n, err := strconv.Atoi(strings.TrimPrefix(fs.Arg(1), "#"))
		if err != nil || n < 1 {
			return fmt.Errorf("%q is not the number of a build; list them with: slip builds%s %s", fs.Arg(1), ref.flags(), ref.name)
		}
		number = n
	} else {
		var resp struct {
			Builds []buildView `json:"builds"`
		}
		if err := c.do(http.MethodGet, ref.path("/builds"), nil, &resp); err != nil {
			return err
		}
		for _, b := range resp.Builds {
			if b.active() {
				number = b.Number
				break
			}
		}
		if number == 0 {
			return fmt.Errorf("%s has no build that waits or runs", ref)
		}
	}
	var b buildView
	if err := c.do(http.MethodPost, ref.path(fmt.Sprintf("/builds/%d/cancel", number)), nil, &b); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s build #%d is canceled. The service keeps running what it ran.\n", ref, b.Number)
	return nil
}

// buildLimit shows or sets how long a build of a service may take.
func buildLimit(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("builds limit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip builds limit [--project P] [--environment E] NAME [90m]

Shows how long a build of a service may take, or sets it, from 1m to 24h. A
build that takes longer is stopped and has failed. It is an hour unless set.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		fs.Usage()
		return errors.New("builds limit needs a service name, and optionally a time such as 90m")
	}
	ref := scope.ref(fs.Arg(0))
	var svc serviceView
	if fs.NArg() == 1 {
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
	} else {
		limit, err := time.ParseDuration(fs.Arg(1))
		if err != nil || limit < time.Second {
			return fmt.Errorf("%q is not a time such as 90m or 2h", fs.Arg(1))
		}
		if err := c.do(http.MethodPut, ref.path("/build-limit"), map[string]int{"timeout_seconds": int(limit / time.Second)}, &svc); err != nil {
			return err
		}
	}
	if svc.Git == nil {
		return fmt.Errorf("%s is not built here: it runs an image", ref)
	}
	limit := time.Hour
	if svc.Git.TimeoutSeconds != 0 {
		limit = time.Duration(svc.Git.TimeoutSeconds) * time.Second
	}
	fmt.Fprintf(stdout, "A build of %s may take %s.\n", ref, shortDuration(limit))
	return nil
}
