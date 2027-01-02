package reconcile

import (
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/workload"
)

func setup(retries int) workload.Spec {
	return workload.Spec{Name: "setup", Image: "setup:1", Once: &workload.Once{Retries: retries, TimeoutSeconds: 60}}
}

// ask has the workload be of a deploy, and returns its status after a pass.
func (h *harness) ask(t *testing.T, spec workload.Spec, deploy uint64, waiting string, done bool) *agentv1.WorkloadStatus {
	t.Helper()
	h.rt.images[spec.Image] = true
	h.desired = Desired{Known: true, Generation: deploy, Workloads: []workload.Spec{spec}, Deploys: map[string]uint64{spec.Name: deploy},
		Waiting: map[string]string{}, OnceDone: map[string]bool{spec.Name: done}}
	if waiting != "" {
		h.desired.Waiting[spec.Name] = waiting
	}
	_ = h.pass(t)
	return h.status.GetWorkloads()[0]
}

func (h *harness) exits(id string, code int) {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	h.rt.containers[id].State, h.rt.containers[id].exitCode = "exited", code
}

const (
	starting = agentv1.WorkloadState_WORKLOAD_STATE_STARTING
	finished = agentv1.WorkloadState_WORKLOAD_STATE_FINISHED
	broken   = agentv1.WorkloadState_WORKLOAD_STATE_FAILED
)

// TestRunsOncePerDeploy: a deploy starts it once, it is left alone when it
// ends, whatever becomes of its container, and the next deploy runs it again
// though nothing about it changed.
func TestRunsOncePerDeploy(t *testing.T) {
	h := newHarness()
	st := h.ask(t, setup(0), 1, "waiting for db", false)
	assertCalls(t, h.rt.takeCalls())
	if st.GetState() != starting || st.GetMessage() != "waiting for db" {
		t.Fatalf("waiting: %v", st)
	}
	st = h.ask(t, setup(0), 1, "", false)
	assertCalls(t, h.rt.takeCalls(), "create c01 dokforge-setup-run-1", "start c01")
	if st.GetState() != starting || st.GetFinishedDeploy() != 0 || h.rt.containers["c01"].cfg.HostConfig.RestartPolicy.Name != "no" {
		t.Fatalf("started: %v", st)
	}
	h.ask(t, setup(0), 1, "", false)
	assertCalls(t, h.rt.takeCalls())

	h.exits("c01", 0)
	for _, done := range []bool{false, true} { // dokd has not heard, then has
		if st = h.ask(t, setup(0), 1, "", done); st.GetState() != finished || st.GetFinishedDeploy() != 1 || st.GetTrouble() != nil {
			t.Fatalf("finished: %v", st)
		}
	}
	assertCalls(t, h.rt.takeCalls())

	// docker system prune.
	delete(h.rt.containers, "c01")
	if st = h.ask(t, setup(0), 1, "", true); st.GetState() != finished {
		t.Fatalf("cleaned up: %v", st)
	}
	assertCalls(t, h.rt.takeCalls())

	h.ask(t, setup(0), 2, "", false)
	assertCalls(t, h.rt.takeCalls(), "create c02 dokforge-setup-run-2", "start c02")
	// A newer deploy stops the run of an older one first.
	h.ask(t, setup(0), 3, "", false)
	assertCalls(t, h.rt.takeCalls(), "stop c02", "remove c02", "create c03 dokforge-setup-run-3", "start c03")
}

func TestRunsOnceAndFails(t *testing.T) {
	h := newHarness()
	h.ask(t, setup(2), 1, "", false)
	if p := h.rt.containers["c01"].cfg.HostConfig.RestartPolicy; p.Name != "on-failure" || p.MaximumRetryCount != 2 {
		t.Fatalf("restart policy %+v", p)
	}
	h.exits("c01", 3)
	h.rt.containers["c01"].restarts = 2
	for _, done := range []bool{false, true} {
		st := h.ask(t, setup(2), 1, "", done)
		if st.GetState() != broken || st.GetFailedDeploy() != 1 || st.GetFailedSpecHash() != setup(2).Hash() || st.GetFinishedDeploy() != 0 ||
			st.GetFailedMessage() != "it exited with code 3, and was tried 3 times" {
			t.Fatalf("failed: %v", st)
		}
	}

	// One that takes too long is stopped, and has failed even if it then
	// exits 0.
	h.ask(t, setup(0), 2, "", false)
	h.rt.takeCalls()
	h.rt.containers["c02"].Created = time.Now().Add(-2 * time.Minute).Unix()
	h.ask(t, setup(0), 2, "", false)
	assertCalls(t, h.rt.takeCalls(), "stop c02")
	h.rt.containers["c02"].finished, h.rt.containers["c02"].exitCode = time.Now(), 0
	if st := h.ask(t, setup(0), 2, "", false); st.GetState() != broken || !strings.Contains(st.GetFailedMessage(), "had not finished after 1m0s") {
		t.Fatalf("too long: %v", st)
	}

	// One that cannot start is not tried again.
	h.rt.failStart["setup:1"] = true
	for range 2 {
		if st := h.ask(t, setup(0), 3, "", false); st.GetState() != broken || st.GetFailedDeploy() != 3 {
			t.Fatalf("cannot start: %v", st)
		}
	}
	if st := h.ask(t, setup(0), 3, "", true); st.GetState() != broken {
		t.Fatalf("cannot start, and dokd knows: %v", st)
	}
}

// TestWaitingKeepsOldVersion: a deploy that waits for another service leaves
// what runs alone.
func TestWaitingKeepsOldVersion(t *testing.T) {
	h := newHarness()
	h.ask(t, web("app:1"), 1, "", false)
	h.rt.takeCalls()
	st := h.ask(t, web("app:2"), 2, "waiting for setup", false)
	assertCalls(t, h.rt.takeCalls())
	if st.GetMessage() != "waiting for setup" || st.GetSpecHash() != web("app:1").Hash() {
		t.Fatalf("%v", st)
	}
	h.ask(t, web("app:2"), 2, "", false)
	if got := h.rt.running(); len(got) != 1 || h.status.GetWorkloads()[0].GetSpecHash() != web("app:2").Hash() {
		t.Fatalf("running %v", got)
	}
}
