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
)

// replicaStatus is one replica of a service, as slipd reports it.
type replicaStatus struct {
	Ordinal  int    `json:"ordinal"`
	NodeID   string `json:"node_id"`
	Workload string `json:"workload"`
	Leaving  bool   `json:"leaving"`
	Status   *struct {
		State   string `json:"state"`
		Message string `json:"message"`
		Current bool   `json:"current"`
	} `json:"status"`
}

// autoscale is when a service gets more replicas, and how many it may have.
type autoscale struct {
	Min               int `json:"min"`
	Max               int `json:"max"`
	CPUPercent        int `json:"cpu_percent,omitempty"`
	RequestsPerMinute int `json:"requests_per_minute,omitempty"`
}

// aim is what each replica should do, in words.
func (a autoscale) aim() string {
	var by []string
	if a.CPUPercent > 0 {
		by = append(by, fmt.Sprintf("%d%% CPU", a.CPUPercent))
	}
	if a.RequestsPerMinute > 0 {
		by = append(by, fmt.Sprintf("%d requests a minute", a.RequestsPerMinute))
	}
	return strings.Join(by, " and ") + " each"
}

// replicaSummary sums up a service's replicas for slip ps: the servers they
// run on, and how many of them run.
func replicaSummary(s serviceView) (servers, state string) {
	var nodes []string
	running := 0
	for _, r := range s.ReplicaStatus {
		nodes = append(nodes, orDash(r.NodeID))
		if r.Status != nil && r.Status.State == "running" {
			running++
		}
	}
	return strings.Join(nodes, ","), fmt.Sprintf("running %d/%d", running, len(s.ReplicaStatus))
}

func scaleService(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scale", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip scale [--project P] [--environment E] NAME REPLICAS
       slip scale [--project P] [--environment E] --min N --max N [--cpu N] [--requests N] NAME
       slip scale [--project P] [--environment E] --off NAME

Runs REPLICAS copies of a service (1 to 20), each on its own server while
there are enough. Every server running one serves the service's domains and
shares requests among all of them, so point the domains' DNS at each of
those servers. A service with volumes, or a database, runs as one.

With --min and --max, Slipway runs as many replicas as the service needs: it
adds some when each uses more than --cpu percent of its CPU limit (of one core
without one), or gets more than --requests a minute, for two minutes, and
removes some after ten quiet ones. --off keeps the number it has now.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	var a autoscale
	fs.IntVar(&a.Min, "min", 1, "the fewest replicas, when it scales automatically")
	fs.IntVar(&a.Max, "max", 0, "the most replicas, when it scales automatically")
	fs.IntVar(&a.CPUPercent, "cpu", 0, "how many percent of its CPU each replica should use (default 70, unless --requests is given)")
	fs.IntVar(&a.RequestsPerMinute, "requests", 0, "how many requests a minute each replica should get")
	off := fs.Bool("off", false, "stop scaling automatically")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var automatic bool
	fs.Visit(func(f *flag.Flag) {
		automatic = automatic || slices.Contains([]string{"min", "max", "cpu", "requests"}, f.Name)
	})

	if automatic || *off {
		if automatic && *off || fs.NArg() != 1 {
			fs.Usage()
			return errors.New("give one service name after the flags, and either --off or --min and --max")
		}
		if automatic && a.Max == 0 {
			return errors.New("say how many replicas it may have with --max")
		}
		return scaleAutomatically(c, scope.ref(fs.Arg(0)), a, *off, stdout)
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return errors.New("scale needs a service name and a number of replicas")
	}
	n, err := strconv.Atoi(fs.Arg(1))
	if err != nil || n < 1 || n > 20 {
		return fmt.Errorf("%q is not a number of replicas from 1 to 20", fs.Arg(1))
	}
	var svc serviceView
	body := map[string]int{"replicas": n}
	if err := c.do(http.MethodPut, scope.ref(fs.Arg(0)).path("/replicas"), body, &svc); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s runs %d replica(s).\n", svc.Name, svc.Replicas)
	for _, r := range svc.ReplicaStatus {
		fmt.Fprintf(stdout, "  replica %d on %s\n", r.Ordinal, orDash(r.NodeID))
	}
	if len(svc.ReplicaStatus) > 1 && len(svc.Domains) > 0 {
		fmt.Fprintln(stdout, "Point the DNS of its domains at every one of these servers.")
	}
	return nil
}

func scaleAutomatically(c *client, ref svcRef, a autoscale, off bool, stdout io.Writer) error {
	var svc serviceView
	if off {
		if err := c.do(http.MethodDelete, ref.path("/autoscale"), nil, &svc); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s no longer scales automatically, and keeps %d replica(s).\n", svc.Name, max(svc.Replicas, 1))
		return nil
	}
	if err := c.do(http.MethodPut, ref.path("/autoscale"), a, &svc); err != nil {
		return err
	}
	if svc.Autoscale != nil {
		a = *svc.Autoscale
	}
	fmt.Fprintf(stdout, "%s runs %d to %d replicas, aiming at %s. Now %d.\n", svc.Name, a.Min, a.Max, a.aim(), max(svc.Replicas, 1))
	if len(svc.Domains) > 0 {
		var servers []string
		for _, r := range svc.ReplicaStatus {
			if r.Ordinal <= a.Min && r.NodeID != "" && !slices.Contains(servers, r.NodeID) {
				servers = append(servers, r.NodeID)
			}
		}
		if len(servers) > 1 {
			fmt.Fprintf(stdout, "Point the DNS of its domains at %s: the replicas there always run, and pass visitors on to the others.\n", strings.Join(servers, ", "))
		}
	}
	return nil
}
