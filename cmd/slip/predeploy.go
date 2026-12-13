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

	"github.com/Disdemon/Slipway/internal/workload"
)

func preDeployCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("pre-deploy", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip pre-deploy [--project P] [--environment E] NAME
       slip pre-deploy [--timeout 20m] [--detach] NAME COMMAND
       slip pre-deploy --remove [--detach] NAME

Shows, sets or removes a service's pre-deploy command: one that runs once per
deploy, after the image is built and before the new version gets traffic,
such as a database migration. It runs in a container of its own, with the
service's variables, secrets, volumes and private network. If it fails or
runs past its timeout, the deploy fails and the old version keeps serving.
slip deploys --output N NAME shows what it printed.

Flags go before NAME. Quote a command that uses shell syntax, such as
slip pre-deploy web 'npm run migrate && npm run seed'.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	timeout := fs.Duration("timeout", 0, "how long the command may run, up to 1h (default 10m)")
	remove := fs.Bool("remove", false, "stop running a command before deploys")
	detach := fs.Bool("detach", false, "return at once instead of waiting for the deploy")
	if err := fs.Parse(args); err != nil {
		return err
	}
	command := strings.TrimSpace(strings.Join(fs.Args()[min(1, fs.NArg()):], " "))
	switch {
	case fs.NArg() == 0:
		fs.Usage()
		return errors.New("pre-deploy needs a service name")
	case strings.HasPrefix(command, "-"):
		return errors.New("flags go before the service name")
	case *remove && command != "":
		return errors.New("--remove takes no command")
	case command == "" && *timeout != 0:
		return errors.New("--timeout goes with a command")
	}
	ref := scope.ref(fs.Arg(0))

	if command == "" && !*remove {
		var svc serviceView
		if err := c.do(http.MethodGet, ref.path(""), nil, &svc); err != nil {
			return err
		}
		if p := svc.Spec.PreDeploy; p != nil {
			fmt.Fprintf(stdout, "%s (timeout %s)\n", p.Command, time.Duration(svc.Spec.PreDeployTimeout())*time.Second)
		} else {
			fmt.Fprintf(stdout, "%s has no pre-deploy command.\n", ref)
		}
		return nil
	}
	seconds, err := preDeployTimeout(*timeout)
	if err != nil {
		return err
	}
	var svc serviceView
	body := map[string]any{"command": command, "timeout_seconds": seconds}
	if err := c.do(http.MethodPut, ref.path("/pre-deploy"), body, &svc); err != nil {
		return err
	}
	return reportDeploy(c, svc, !*detach, waitTimeout(svc.Spec), stdout)
}

// preDeployTimeout checks a timeout flag and returns it in seconds; 0 keeps
// the default.
func preDeployTimeout(d time.Duration) (int, error) {
	if d == 0 {
		return 0, nil
	}
	if d < time.Second || d%time.Second != 0 || d > workload.MaxPreDeployTimeout*time.Second {
		return 0, fmt.Errorf("timeout %s: use whole seconds up to 1h, such as 90s or 20m", d)
	}
	return int(d / time.Second), nil
}

// preDeployLog prints what a deploy's pre-deploy command did.
func preDeployLog(c *client, ref svcRef, number int, stdout io.Writer) error {
	var log struct {
		Command string `json:"command"`
		Status  string `json:"status"`
		Output  string `json:"output"`
	}
	if err := c.do(http.MethodGet, ref.path("/deploys/"+strconv.Itoa(number)+"/pre-deploy"), nil, &log); err != nil {
		return err
	}
	if log.Command == "" {
		fmt.Fprintf(stdout, "%s deploy #%d had no pre-deploy command.\n", ref, number)
		return nil
	}
	fmt.Fprintf(stdout, "Pre-deploy command of %s deploy #%d: %s (%s)\n", ref, number, log.Command, orDash(log.Status))
	if out := strings.TrimRight(log.Output, "\n"); out != "" {
		fmt.Fprintln(stdout, out)
	}
	return nil
}
