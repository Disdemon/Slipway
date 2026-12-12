package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// replicaStatus is one replica of a service, as slipd reports it.
type replicaStatus struct {
	Ordinal  int    `json:"ordinal"`
	NodeID   string `json:"node_id"`
	Workload string `json:"workload"`
	Status   *struct {
		State   string `json:"state"`
		Message string `json:"message"`
		Current bool   `json:"current"`
	} `json:"status"`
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

Runs REPLICAS copies of a service (1 to 20), each on its own server while
there are enough. Every server running one serves the service's domains and
shares requests among all of them, so point the domains' DNS at each of
those servers. A service with volumes, or a database, runs as one.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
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
