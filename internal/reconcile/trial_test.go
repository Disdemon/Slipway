package reconcile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/workload"
)

// restarted is a new agent on the same server: it knows only what Docker and
// the data directory say.
func (h *harness) restarted() *harness {
	next := newHarness()
	next.rt, next.w.Runtime = h.rt, h.rt
	next.w.TrialsFile = h.w.TrialsFile
	next.desired = h.desired
	h.rt.takeCalls()
	return next
}

// interrupted runs web 1.26, then stops the agent while it checks the health
// of what change makes of it, and returns the next agent.
func interrupted(t *testing.T, change func(*workload.Spec)) (*harness, workload.Spec) {
	t.Helper()
	h := newHarness()
	h.w.TrialsFile = filepath.Join(t.TempDir(), "rollouts.json")
	h.rt.images["nginx:1.26"], h.rt.images["nginx:1.27"], h.rt.images["nginx:1.28"] = true, true, true
	spec := web("nginx:1.26")
	if change != nil {
		change(&spec)
	}
	h.routed(1, 1, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}

	spec.Image = "nginx:1.27"
	spec.Health = &workload.HealthCheck{Path: "/up", TimeoutSeconds: 1}
	h.routed(2, 2, spec)
	ctx, stop := context.WithCancel(context.Background())
	h.probe = func(ProbeTarget) error { stop(); return errors.New("not yet") }
	h.status = nil
	if err := h.w.Reconcile(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	if h.status != nil {
		t.Fatalf("an agent that is stopping reported %v", h.status)
	}
	if h.rt.containers["c02"] == nil || h.rt.containers["c02"].State != "running" {
		t.Fatal("the new container did not survive the agent")
	}
	return h.restarted(), spec
}

func unhealthy(ProbeTarget) error { return errors.New("GET /up answered 503") }

func TestRestartedAgentFinishesTheHealthCheck(t *testing.T) {
	h, spec := interrupted(t, nil)
	old := "dokforge-web-" + web("nginx:1.26").Hash()[:8]
	tries := 0
	h.probe = func(ProbeTarget) error {
		if s := h.w.Serving("web"); s != old {
			t.Errorf("served by %q before the check passed", s)
		}
		if tries++; tries < 3 {
			return errors.New("not yet")
		}
		return nil
	}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if tries != 3 {
		t.Fatalf("probed %d times", tries)
	}
	assertCalls(t, h.rt.takeCalls(), "stop c01", "remove c01")
	st := h.status.GetWorkloads()[0]
	if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || st.GetSpecHash() != spec.Hash() || st.GetContainerId() != "c02" {
		t.Fatalf("status = %v", st)
	}

	// It has passed now, and is not checked again by the agent after that.
	h = h.restarted()
	h.probe = unhealthy
	if err := h.pass(t); err != nil || len(h.probes) != 0 {
		t.Fatalf("err = %v, %d probes", err, len(h.probes))
	}
	assertCalls(t, h.rt.takeCalls())
}

func TestRestartedAgentKeepsTheOldVersionWhenTheNewOneIsBroken(t *testing.T) {
	h, spec := interrupted(t, nil)
	h.probe = unhealthy
	if err := h.pass(t); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err = %v", err)
	}
	assertCalls(t, h.rt.takeCalls(), "remove c02")
	st := h.status.GetWorkloads()[0]
	if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || st.GetContainerId() != "c01" || st.GetSpecHash() == spec.Hash() ||
		st.GetFailedDeploy() != 2 || st.GetFailedSpecHash() != spec.Hash() {
		t.Fatalf("status = %v", st)
	}
	// Once: it is not rolled out again for the same deploy.
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
}

func TestRestartedAgentStartsWhatAStopFirstRolloutStopped(t *testing.T) {
	h, _ := interrupted(t, func(s *workload.Spec) { s.StopFirst = true })
	if h.rt.containers["c01"].State != "exited" {
		t.Fatal("the two ran side by side")
	}
	h.probe = unhealthy
	if err := h.pass(t); err == nil {
		t.Fatal("the broken version went live")
	}
	assertCalls(t, h.rt.takeCalls(), "remove c02", "start c01")
	if st := h.status.GetWorkloads()[0]; st.GetContainerId() != "c01" || st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || st.GetFailedDeploy() != 2 {
		t.Fatalf("status = %v", st)
	}
}

// The agent was killed after it stopped the old container, before it made the
// new one, or before that had started.
func TestAgentKilledBeforeTheNewContainerRan(t *testing.T) {
	for _, made := range []bool{false, true} {
		h, spec := interrupted(t, func(s *workload.Spec) { s.StopFirst = true })
		h.rt.containers["c02"].State = "created"
		want := []string{"remove c02"}
		if !made {
			delete(h.rt.containers, "c02")
			want = nil
		}
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
		want = append(want, "start c01", "stop c01", "create c03 dokforge-web-"+spec.Hash()[:8], "start c03", "remove c01")
		assertCalls(t, h.rt.takeCalls(), want...)
	}
}

func TestNewerVersionReplacesAnUnfinishedDeploy(t *testing.T) {
	h, spec := interrupted(t, func(s *workload.Spec) { s.StopFirst = true })
	spec.Image = "nginx:1.28"
	h.routed(3, 3, spec)
	h.probe = unhealthy
	if err := h.pass(t); err == nil {
		t.Fatal("the broken version went live")
	}
	// Back to the version that was checked, not to the one that never was.
	assertCalls(t, h.rt.takeCalls(), "stop c02", "remove c02", "start c01",
		"stop c01", "create c03 dokforge-web-"+spec.Hash()[:8], "start c03", "remove c03", "start c01")
	if st := h.status.GetWorkloads()[0]; st.GetContainerId() != "c01" || st.GetFailedDeploy() != 3 {
		t.Fatalf("status = %v", st)
	}
}

// After the whole server restarted, the new container may be down, and the
// old one may be gone.
func TestUnfinishedDeployAfterTheServerRestarted(t *testing.T) {
	h, spec := interrupted(t, nil)
	h.rt.containers["c02"].State = "exited"
	delete(h.rt.containers, "c01")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "start c02")
	if st := h.status.GetWorkloads()[0]; st.GetSpecHash() != spec.Hash() {
		t.Fatalf("status = %v", st)
	}

	h, _ = interrupted(t, nil)
	delete(h.rt.containers, "c01")
	h.probe = unhealthy
	if err := h.pass(t); err == nil {
		t.Fatal("the broken version went live")
	}
	st := h.status.GetWorkloads()[0]
	if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_FAILED || st.GetFailedDeploy() != 2 || h.w.Serving("web") != "" {
		t.Fatalf("status = %v", st)
	}
}

func TestUnfinishedDeployWithoutAHealthCheck(t *testing.T) {
	h := newHarness()
	h.w.TrialsFile = filepath.Join(t.TempDir(), "rollouts.json")
	h.rt.images["bot:1"], h.rt.images["bot:2"] = true, true
	spec := workload.Spec{Name: "bot", Image: "bot:1"}
	h.set(1, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	// Killed right after it started the new one, which has crashed since.
	spec.Image = "bot:2"
	spec.Health = &workload.HealthCheck{TimeoutSeconds: 1}
	h.set(2, spec)
	h.w.setTrial("bot", trial{Container: containerName("bot", spec.Hash(), "")})
	h.rt.crash["bot:2"] = true
	cfg := h.w.containerConfig(spec, spec.Image, spec.Hash())
	id, err := h.rt.CreateContainer(context.Background(), containerName("bot", spec.Hash(), ""), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.rt.StartContainer(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	h = h.restarted()
	if err := h.pass(t); err == nil || !strings.Contains(err.Error(), "exited with code 1") {
		t.Fatalf("err = %v", err)
	}
	if st := h.status.GetWorkloads()[0]; st.GetContainerId() != "c01" || st.GetFailedSpecHash() != spec.Hash() {
		t.Fatalf("status = %v", st)
	}
}

// What runs when an agent that writes trials down is installed has passed.
func TestContainersWithoutATrialHavePassed(t *testing.T) {
	h, spec := interrupted(t, nil)
	if err := os.Remove(h.w.TrialsFile); err != nil {
		t.Fatal(err)
	}
	h.probe = unhealthy
	if err := h.pass(t); err != nil || len(h.probes) != 0 {
		t.Fatalf("err = %v, %d probes", err, len(h.probes))
	}
	if st := h.status.GetWorkloads()[0]; st.GetSpecHash() != spec.Hash() {
		t.Fatalf("status = %v", st)
	}
}

// A container that failed but could not be removed must not serve after all.
func TestFailedContainerThatStaysCountsForNothing(t *testing.T) {
	h, spec := interrupted(t, func(s *workload.Spec) { s.StopFirst = true })
	h.probe = unhealthy
	h.rt.failRemove = true
	if err := h.pass(t); err == nil {
		t.Fatal("the broken version went live")
	}
	h.probe = nil
	for range 2 {
		if err := h.pass(t); err == nil || !strings.Contains(err.Error(), "not answering") {
			t.Fatalf("err = %v", err)
		}
		if st := h.status.GetWorkloads()[0]; st.GetSpecHash() == spec.Hash() || st.GetFailedDeploy() != 2 {
			t.Fatalf("status = %v", st)
		}
	}
	h.rt.failRemove = false
	h.rt.takeCalls()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "remove c02", "start c01")
	if st := h.status.GetWorkloads()[0]; st.GetContainerId() != "c01" || st.GetFailedDeploy() != 2 {
		t.Fatalf("status = %v", st)
	}
}

func TestTrialsOfRemovedWorkloadsAreForgotten(t *testing.T) {
	h, _ := interrupted(t, nil)
	h.set(3)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if len(h.rt.containers) != 0 {
		t.Fatalf("containers left: %v", h.rt.containers)
	}
	if raw, err := os.ReadFile(h.w.TrialsFile); err != nil || string(raw) != "{}" {
		t.Fatalf("trials = %s, %v", raw, err)
	}
}
