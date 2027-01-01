package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

// deploySummary is a service's latest deploy as the API returns it.
type deploySummary struct {
	Number     int    `json:"number"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	RollbackOf int    `json:"rollback_of"`
	Automatic  bool   `json:"automatic"`
	// PreDeployStatus is how the pre-deploy command ended, if there was one.
	PreDeployStatus string `json:"pre_deploy_status"`
}

// deployView is one deploy from the history.
type deployView struct {
	deploySummary
	Spec       workload.Spec `json:"spec"`
	CreatedAt  time.Time     `json:"created_at"`
	FinishedAt *time.Time    `json:"finished_at"`
	// HasOutput is set when what the container of a failed deploy wrote was
	// kept.
	HasOutput bool `json:"has_output"`
}

// pollInterval is how often waiting commands ask about a deploy.
var pollInterval = time.Second

type deployList struct {
	Deploys []deployView `json:"deploys"`
}

func getDeploys(c *client, svc svcRef) ([]deployView, error) {
	var resp deployList
	err := c.do(http.MethodGet, svc.path("/deploys"), nil, &resp)
	return resp.Deploys, err
}

// waitForDeploy follows a deploy until it finishes, and prints the outcome.
// It returns an error if the deploy failed, or did not finish in time.
func waitForDeploy(c *client, svc svcRef, number int, timeout time.Duration, stdout io.Writer) error {
	ref := fmt.Sprintf("%s deploy #%d", svc, number)
	fmt.Fprintf(stdout, "Waiting for %s to pass its health check...\n", ref)
	deadline := time.Now().Add(timeout)
	for {
		var resp deployList
		if err := c.poll(svc.path("/deploys"), &resp, deadline, stdout); err != nil {
			return err
		}
		deploys := resp.Deploys
		var d *deployView
		for i := range deploys {
			if deploys[i].Number == number {
				d = &deploys[i]
			}
		}
		if d == nil {
			return fmt.Errorf("%s is no longer listed", ref)
		}
		switch d.Status {
		case "succeeded":
			fmt.Fprintf(stdout, "%s succeeded.\n", ref)
			return nil
		case "superseded":
			fmt.Fprintf(stdout, "%s was replaced by a newer deploy before it finished.\n", ref)
			return nil
		case "failed":
			fmt.Fprintf(stdout, "%s failed: %s\n", ref, orDash(d.Message))
			if d.PreDeployStatus == "failed" {
				if err := preDeployLog(c, svc, number, stdout); err != nil {
					fmt.Fprintf(stdout, "Its output could not be read: %v\n", err)
				}
			}
			if d.HasOutput {
				if err := failedOutput(c, svc, number, stdout); err != nil {
					fmt.Fprintf(stdout, "What the app wrote could not be read: %v\n", err)
				}
			}
			if latest := deploys[0]; latest.Number > number && latest.Automatic {
				fmt.Fprintf(stdout, "Rolled back to deploy #%d, which kept serving throughout.\n", latest.RollbackOf)
			} else {
				fmt.Fprintln(stdout, "There is no earlier deploy that succeeded to roll back to.")
			}
			return errors.New("deploy failed")
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stdout, "%s is still pending. Follow it with: slip deploys%s %s\n", ref, svc.flags(), svc.name)
			return errStillGoing
		}
		time.Sleep(pollInterval)
	}
}

// failedOutput prints the end of what the container of a failed deploy wrote.
func failedOutput(c *client, svc svcRef, number int, stdout io.Writer) error {
	var out struct {
		Output string `json:"output"`
	}
	if err := c.do(http.MethodGet, svc.path("/deploys/"+strconv.Itoa(number)+"/output"), nil, &out); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "What the app wrote before it failed:\n%s\n", strings.TrimRight(out.Output, "\n"))
	return nil
}

// reportDeploy prints what a run or rollback started and waits for it
// unless detach is set.
func reportDeploy(c *client, svc serviceView, wait bool, timeout time.Duration, stdout io.Writer) error {
	d, ref := svc.Deploy, svc.ref()
	switch {
	case svc.NodeID == "":
		fmt.Fprintf(stdout, "%s saved as deploy #%d. It will start when a server can run it.\n", ref, d.Number)
		return nil
	case d.Status != "pending":
		fmt.Fprintf(stdout, "%s is unchanged; deploy #%d %s.\n", ref, d.Number, d.Status)
		return nil
	}
	fmt.Fprintf(stdout, "%s deploy #%d set on %s.\n", ref, d.Number, svc.NodeID)
	if !wait {
		fmt.Fprintf(stdout, "Follow it with: slip deploys%s %s\n", ref.flags(), svc.Name)
		return nil
	}
	return waitForDeploy(c, ref, d.Number, timeout, stdout)
}

func listDeploys(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("deploys", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	output := fs.Int("output", 0, "print what deploy N's pre-deploy command printed, and its app if it failed")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("deploys needs exactly one service name")
	}
	deploys, err := getDeploys(c, scope.ref(fs.Arg(0)))
	if err != nil {
		return err
	}
	if *output != 0 {
		i := slices.IndexFunc(deploys, func(d deployView) bool { return d.Number == *output })
		if i < 0 || !deploys[i].HasOutput {
			return preDeployLog(c, scope.ref(fs.Arg(0)), *output, stdout)
		}
		if deploys[i].PreDeployStatus != "" {
			if err := preDeployLog(c, scope.ref(fs.Arg(0)), *output, stdout); err != nil {
				return err
			}
		}
		return failedOutput(c, scope.ref(fs.Arg(0)), *output, stdout)
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "DEPLOY\tSTATUS\tIMAGE\tCREATED\tTOOK\tNOTE")
	for _, d := range deploys {
		took := "-"
		if d.FinishedAt != nil {
			took = d.FinishedAt.Sub(d.CreatedAt).Round(time.Second).String()
		}
		fmt.Fprintf(tw, "#%d\t%s\t%s\t%s\t%s\t%s\n", d.Number, d.Status, d.Spec.Image,
			d.CreatedAt.Local().Format(time.DateTime), took, deployNote(d.deploySummary))
	}
	return tw.Flush()
}

func deployNote(d deploySummary) string {
	var parts []string
	if d.RollbackOf != 0 {
		if d.Automatic {
			parts = append(parts, fmt.Sprintf("automatic rollback to #%d", d.RollbackOf))
		} else {
			parts = append(parts, fmt.Sprintf("rollback to #%d", d.RollbackOf))
		}
	}
	if d.Message != "" {
		parts = append(parts, d.Message)
	}
	return strings.Join(parts, ": ")
}

func rollbackService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("rollback", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip rollback [--project P] [--environment E] [--to N] NAME

Returns a service to the spec of an earlier deploy that succeeded: deploy N,
or the newest one before the latest deploy. The rollback is a new deploy,
health-checked like any other.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	to := fs.Int("to", 0, "deploy number to return to; by default the previous one that succeeded")
	detach := fs.Bool("detach", false, "return at once instead of waiting for the rollback")
	timeout := fs.Duration("wait", 10*time.Minute, "how long to wait for the rollback")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("rollback needs exactly one service name")
	}
	var body any
	if *to != 0 {
		body = map[string]int{"to": *to}
	}
	var svc serviceView
	if err := c.do(http.MethodPost, scope.ref(fs.Arg(0)).path("/rollback"), body, &svc); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Rolling back to deploy #%d.\n", svc.Deploy.RollbackOf)
	return reportDeploy(c, svc, !*detach, *timeout, stdout)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// healthFlags are the health check flags of slip run.
type healthFlags struct {
	path    *string
	port    *int
	timeout *time.Duration
	restart *bool
}

func addHealthFlags(fs *flag.FlagSet) healthFlags {
	return healthFlags{
		path:    fs.String("health-path", "", "HTTP path that must answer 2xx or 3xx before the new version gets traffic, such as /healthz"),
		port:    fs.Int("health-port", 0, "container port to health-check; by default the domain's port or the first published port"),
		timeout: fs.Duration("health-timeout", 0, "how long a new version has to pass its health check (default 60s)"),
		restart: fs.Bool("health-restart", true, "restart it when it stops answering while it runs, and pause it when it keeps crashing"),
	}
}

func (h healthFlags) check() (*workload.HealthCheck, error) {
	hc := &workload.HealthCheck{Path: *h.path, Port: *h.port, NoRestart: !*h.restart}
	if *h.timeout != 0 {
		if *h.timeout < time.Second || *h.timeout%time.Second != 0 {
			return nil, fmt.Errorf("--health-timeout %s: use whole seconds, such as 30s or 2m", h.timeout)
		}
		hc.TimeoutSeconds = int(*h.timeout / time.Second)
	}
	if *hc == (workload.HealthCheck{}) {
		return nil, nil
	}
	if hc.Path != "" && !strings.HasPrefix(hc.Path, "/") {
		return nil, fmt.Errorf("--health-path %q must start with /", hc.Path)
	}
	return hc, nil
}

// waitTimeout is how long slip run waits: the health check's time plus
// room for pulling the image.
func waitTimeout(spec workload.Spec) time.Duration {
	d := time.Duration(spec.HealthTimeout())*time.Second + 10*time.Minute
	if spec.PreDeploy != nil {
		d += time.Duration(spec.PreDeployTimeout()) * time.Second
	}
	return d
}
