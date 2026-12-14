package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"
)

// waitForCI shows or sets whether a service deploys a pushed commit only once
// its CI passed. See docs/adr/0052-wait-for-ci.md.
func waitForCI(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("wait-for-ci", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip wait-for-ci [--project P] [--environment E] NAME
       slip wait-for-ci [--project P] [--environment E] [--timeout 30m] [--min-wait 5m] NAME on
       slip wait-for-ci [--project P] [--environment E] NAME off

Turned on, a commit pushed to a service's branch is built and deployed only
once every status and check the git host reports on it has succeeded. A commit
whose CI fails, or does not finish within the limit, is not deployed, and
neither is one with no checks after 10 minutes. Passing checks are believed
only once the minimum wait from the push is over, so that one which reports
late is not missed. A newer push replaces one still waiting, and a rollback
cancels it. Previews of the service do the same. slip deploy, redeploys and
rollbacks themselves do not wait.

Turning it off lets a waiting build go ahead.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	timeout := fs.Duration("timeout", 0, "how long to wait for CI, 1m to 24h (default 1h, or what the service has)")
	minWait := fs.Duration("min-wait", 0, "the least to wait after a push for checks to report, 30s to 1h (default 2m, or what the service has)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 || (fs.NArg() == 2 && fs.Arg(1) != "on" && fs.Arg(1) != "off") ||
		((*timeout != 0 || *minWait != 0) && (fs.NArg() != 2 || fs.Arg(1) != "on")) {
		fs.Usage()
		return errors.New("wait-for-ci needs a service name and optionally on or off; --timeout and --min-wait go with on")
	}
	ref := scope.ref(fs.Arg(0))
	var svc serviceView
	if fs.NArg() == 1 {
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		if svc.Git == nil {
			return fmt.Errorf("%s is not built from git", ref)
		}
	} else {
		body := map[string]any{"enabled": fs.Arg(1) == "on",
			"timeout_seconds": int(*timeout / time.Second), "min_wait_seconds": int(*minWait / time.Second)}
		if err := c.do(http.MethodPut, ref.path("/wait-for-ci"), body, &svc); err != nil {
			return err
		}
	}
	if svc.Git == nil || svc.Git.WaitForCI == nil || !*svc.Git.WaitForCI {
		fmt.Fprintf(stdout, "%s deploys pushed commits without waiting for CI.\n", ref)
		return nil
	}
	limit := time.Hour
	if svc.Git.CITimeoutSeconds != 0 {
		limit = time.Duration(svc.Git.CITimeoutSeconds) * time.Second
	}
	least := 2 * time.Minute
	if svc.Git.CIMinWaitSeconds != 0 {
		least = time.Duration(svc.Git.CIMinWaitSeconds) * time.Second
	}
	fmt.Fprintf(stdout, "%s deploys a pushed commit only once its CI passed, waiting at least %s and at most %s.\n", ref, least, limit)
	return nil
}
