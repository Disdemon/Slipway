package reconcile

import (
	"context"
	"errors"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// logRuntime is a fakeRuntime that can read logs: each container's output
// names it.
type logRuntime struct {
	*fakeRuntime
	asked  []int
	output string
}

func (r *logRuntime) Logs(_ context.Context, id string, opts docker.LogOptions) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.containers[id]; !ok {
		return "", errors.New("no such container")
	}
	r.asked = append(r.asked, opts.Tail)
	if r.output != "" {
		return r.output, nil
	}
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
	if st := h.status.GetWorkloads()[0]; st.GetFailedDeploy() != 2 || st.GetFailedOutput() != "output of c02\n" {
		t.Fatalf("dokd is told %v", st)
	}
	if got := lastOf("first line\nsecond\nthird\n", 15); got != "second\nthird\n" {
		t.Fatalf("the end is %q", got)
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
	// Following: only lines after since. Searching: the matching lines of
	// many more, the last few of them.
	rt.output = "2026-12-11T10:00:00Z GET /\n2026-12-11T10:00:01.5Z ERROR db down\n2026-12-11T10:00:02Z error again\n2026-12-11T10:00:03Z GET /health\n"
	rep, err = h.w.Logs(context.Background(), &agentv1.LogsRequest{Workload: "web", Lines: 100, Since: "2026-12-11T10:00:01.5Z"})
	if err != nil || rep.GetLogs() != "2026-12-11T10:00:02Z error again\n2026-12-11T10:00:03Z GET /health\n" {
		t.Fatalf("since: %q %v", rep.GetLogs(), err)
	}
	rep, err = h.w.Logs(context.Background(), &agentv1.LogsRequest{Workload: "web", Lines: 1, Query: "Error"})
	if err != nil || rep.GetLogs() != "2026-12-11T10:00:02Z error again\n" || rt.asked[len(rt.asked)-1] != DefaultSearchLines {
		t.Fatalf("query: %q %v, asked %v", rep.GetLogs(), err, rt.asked)
	}
	if _, err := h.w.Logs(context.Background(), &agentv1.LogsRequest{Workload: "web", Since: "yesterday"}); err == nil {
		t.Fatal("a bad since is an error")
	}
	rt.output = ""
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
