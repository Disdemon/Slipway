package reconcile

import (
	"context"
	"errors"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/workload"
)

// logRuntime is a fakeRuntime that can read logs: each container's output
// names it.
type logRuntime struct {
	*fakeRuntime
	asked []int
}

func (r *logRuntime) Logs(_ context.Context, id string, lines int) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.containers[id]; !ok {
		return "", errors.New("no such container")
	}
	r.asked = append(r.asked, lines)
	return "output of " + id + "\n", nil
}

func TestFailedRolloutKeepsItsLogs(t *testing.T) {
	h := newHarness()
	rt := &logRuntime{fakeRuntime: h.rt}
	h.w.Runtime = rt
	h.rt.images["nginx:1.26"], h.rt.images["nginx:1.27"] = true, true
	h.routed(1, 1, web("nginx:1.26"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if _, _, failed := h.w.FailedLogs("web"); failed {
		t.Fatal("no rollout failed yet")
	}

	bad := web("nginx:1.27")
	bad.Health = &workload.HealthCheck{Path: "/healthz", TimeoutSeconds: 1}
	h.probe = func(t ProbeTarget) error {
		if t.Path == "/healthz" {
			return errors.New("GET /healthz answered 503 Service Unavailable")
		}
		return nil
	}
	h.routed(2, 2, bad)
	if err := h.pass(t); err == nil {
		t.Fatal("the rollout should fail")
	}
	// c02 failed and was removed, but its output was read first.
	deploy, logs, failed := h.w.FailedLogs("web")
	if !failed || deploy != 2 || logs != "output of c02\n" || rt.asked[0] != FailedLogLines {
		t.Fatalf("FailedLogs = %d %q %v, asked %v", deploy, logs, failed, rt.asked)
	}
	if _, ok := h.rt.containers["c02"]; ok {
		t.Fatal("the failed container is still there")
	}

	// A request gets the serving container's output and the failed one's.
	rep, err := h.w.Logs(context.Background(), &agentv1.LogsRequest{Workload: "web", Lines: 50_000})
	if err != nil {
		t.Fatal(err)
	}
	if rep.GetLogs() != "output of c01\n" || rep.GetContainerState() != "running" ||
		rep.GetFailedDeploy() != 2 || rep.GetFailedLogs() != "output of c02\n" {
		t.Fatalf("reply = %v", rep)
	}
	if got := rt.asked[len(rt.asked)-1]; got != MaxLogLines {
		t.Fatalf("asked for %d lines, want the cap %d", got, MaxLogLines)
	}
	if _, err := h.w.Logs(context.Background(), &agentv1.LogsRequest{Workload: "db"}); err == nil || !strings.Contains(err.Error(), "no workload") {
		t.Fatalf("a workload the node does not run: %v", err)
	}

	// A good deploy forgets the failure.
	h.probe = nil
	h.routed(3, 3, web("nginx:1.26"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if _, _, failed := h.w.FailedLogs("web"); failed {
		t.Fatal("failure still remembered")
	}
}

func TestLogsWithoutALogReader(t *testing.T) {
	h := newHarness()
	h.set(1, web("nginx:1.26"))
	if _, err := h.w.Logs(context.Background(), &agentv1.LogsRequest{Workload: "web"}); err == nil {
		t.Fatal("want an error")
	}
}
