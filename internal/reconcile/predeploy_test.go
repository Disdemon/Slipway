package reconcile

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/workload"
)

// preDeployRuntime reads logs and entrypoints as Docker does.
type preDeployRuntime struct {
	*logRuntime
	entrypoints map[string][]string
	envs        map[string][]string
}

func (r *preDeployRuntime) ImageEnv(_ context.Context, ref string) ([]string, error) {
	return r.envs[ref], nil
}

func (r *preDeployRuntime) ImageEntrypoint(_ context.Context, ref string) ([]string, error) {
	return r.entrypoints[ref], nil
}

func migrating(image string) workload.Spec {
	return workload.Spec{Name: "web", Image: image, PreDeploy: &workload.PreDeploy{Command: "npm run migrate"}}
}

func (h *harness) preDeploy() *preDeployRuntime {
	rt := &preDeployRuntime{logRuntime: &logRuntime{fakeRuntime: h.rt, output: "migrating\n"}, entrypoints: map[string][]string{}}
	h.w.Runtime = rt
	return rt
}

func (h *harness) asked(gen, deploy uint64, spec workload.Spec, step agentv1.PreDeployStep) {
	h.desired = Desired{Known: true, Generation: gen, Workloads: []workload.Spec{spec},
		Deploys:       map[string]uint64{spec.Name: deploy},
		PreDeployStep: map[string]agentv1.PreDeployStep{spec.Name: step}}
}

// end makes the pre-deploy container exit.
func (h *harness) end(t *testing.T, id string, code int) {
	t.Helper()
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	c := h.rt.containers[id]
	if c == nil || c.Labels[LabelPreDeploy] != "true" {
		t.Fatalf("no pre-deploy container %s", id)
	}
	c.State, c.exitCode = "exited", code
}

const (
	runStep  = agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN
	noStep   = agentv1.PreDeployStep_PRE_DEPLOY_STEP_UNSPECIFIED
	waitStep = agentv1.PreDeployStep_PRE_DEPLOY_STEP_WAIT
)

func (h *harness) pre(t *testing.T) (*agentv1.WorkloadStatus, *agentv1.PreDeployStatus) {
	t.Helper()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	st := h.status.GetWorkloads()[0]
	return st, st.GetPreDeploy()
}

// TestPreDeployRunsBeforeRollout checks the command runs once, in a
// container of its own, and that the old version keeps serving until it
// succeeded.
func TestPreDeployRunsBeforeRollout(t *testing.T) {
	h := newHarness()
	h.preDeploy()
	h.rt.images["app:1"], h.rt.images["app:2"] = true, true
	h.set(1, web("app:1"))
	_ = h.pass(t)
	h.rt.takeCalls()

	h.asked(2, 2, migrating("app:2"), runStep)
	st, pre := h.pre(t)
	assertCalls(t, h.rt.takeCalls(), "create c02 dokforge-web-pre-deploy-2", "start c02")
	cfg := h.rt.containers["c02"].cfg
	if !slices.Equal(cfg.Cmd, []string{"npm", "run", "migrate"}) || cfg.HostConfig.RestartPolicy.Name != "no" ||
		cfg.Labels[LabelWorkload] != "" || cfg.Labels[LabelManaged] != "" || cfg.ExposedPorts != nil {
		t.Fatalf("pre-deploy container: %+v", cfg)
	}
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_RUNNING || st.GetSpecHash() != web("app:1").Hash() ||
		st.GetMessage() != "running the pre-deploy command" || h.w.Serving("web") != "dokforge-web-"+web("app:1").Hash()[:8] {
		t.Fatalf("status while running = %v", st)
	}
	// Still running: nothing more happens.
	h.pre(t)
	assertCalls(t, h.rt.takeCalls())

	h.end(t, "c02", 0)
	st, pre = h.pre(t)
	newName := "dokforge-web-" + migrating("app:2").Hash()[:8]
	assertCalls(t, h.rt.takeCalls(), "create c03 "+newName, "start c03", "stop c01", "remove c01")
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED || pre.GetOutput() != "migrating\n" ||
		pre.GetDeploy() != 2 || st.GetSpecHash() != migrating("app:2").Hash() {
		t.Fatalf("status after success = %v", st)
	}
	// Until dokd has heard, the container stays and nothing runs again.
	_, pre = h.pre(t)
	assertCalls(t, h.rt.takeCalls())
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED {
		t.Fatalf("pre = %v", pre)
	}
	h.asked(3, 2, migrating("app:2"), noStep)
	h.pre(t)
	assertCalls(t, h.rt.takeCalls(), "remove c02")
}

func TestPreDeployFailureKeepsOldServing(t *testing.T) {
	h := newHarness()
	h.preDeploy()
	h.rt.images["app:1"], h.rt.images["app:2"] = true, true
	h.set(1, web("app:1"))
	_ = h.pass(t)
	h.rt.takeCalls()

	h.asked(2, 2, migrating("app:2"), runStep)
	h.pre(t)
	h.end(t, "c02", 3)
	st, pre := h.pre(t)
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED || pre.GetMessage() != "exited with code 3" ||
		st.GetSpecHash() != web("app:1").Hash() || st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING ||
		st.GetMessage() != "deploy failed: pre-deploy command exited with code 3" {
		t.Fatalf("status = %v", st)
	}
	if !slices.Equal(h.rt.running(), []string{"web"}) {
		t.Fatalf("running: %v", h.rt.running())
	}
	h.rt.takeCalls()
	// A new pass, as after an agent restart, reads the same end.
	_, pre = h.pre(t)
	assertCalls(t, h.rt.takeCalls())
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED {
		t.Fatalf("pre = %v", pre)
	}
}

func TestPreDeployTimesOut(t *testing.T) {
	h := newHarness()
	h.preDeploy()
	h.rt.images["app:2"] = true
	spec := migrating("app:2")
	spec.PreDeploy.TimeoutSeconds = 60
	h.asked(1, 1, spec, runStep)
	h.pre(t)
	h.rt.containers["c01"].started = time.Now().Add(-2 * time.Minute)
	h.rt.takeCalls()
	st, _ := h.pre(t)
	assertCalls(t, h.rt.takeCalls(), "stop c01")
	if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_STARTING {
		t.Fatalf("status = %v", st)
	}
	h.rt.containers["c01"].finished = time.Now()
	h.rt.containers["c01"].exitCode = 0 // a command may exit cleanly on SIGTERM
	st, pre := h.pre(t)
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED || pre.GetMessage() != "timed out after 1m0s" ||
		st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_FAILED {
		t.Fatalf("status = %v", st)
	}
}

// TestPreDeployWaitsForTheEarlierOne checks a newer deploy does not run its
// command, or roll out, while an earlier one's still runs.
func TestPreDeployWaitsForTheEarlierOne(t *testing.T) {
	h := newHarness()
	h.preDeploy()
	h.rt.images["app:2"], h.rt.images["app:3"] = true, true
	h.asked(1, 1, migrating("app:2"), runStep)
	h.pre(t)
	h.rt.takeCalls()

	h.asked(2, 2, migrating("app:3"), runStep)
	st, _ := h.pre(t)
	assertCalls(t, h.rt.takeCalls())
	if !strings.Contains(st.GetMessage(), "earlier deploy") {
		t.Fatalf("status = %v", st)
	}
	// Without a command of its own, the newer one waits too.
	h.asked(3, 3, web("app:3"), noStep)
	st, _ = h.pre(t)
	assertCalls(t, h.rt.takeCalls())
	if !strings.Contains(st.GetMessage(), "earlier deploy") {
		t.Fatalf("status = %v", st)
	}
	h.end(t, "c01", 0)
	h.pre(t)
	calls := h.rt.takeCalls()
	if !slices.Contains(calls, "remove c01") {
		t.Fatalf("calls = %q", calls)
	}
}

func TestPreDeployWaitKeepsWhatRuns(t *testing.T) {
	h := newHarness()
	h.preDeploy()
	h.rt.images["app:2"] = true
	h.asked(1, 1, migrating("app:2"), waitStep)
	st, pre := h.pre(t)
	assertCalls(t, h.rt.takeCalls())
	if pre != nil || st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_STARTING {
		t.Fatalf("status = %v", st)
	}
}

// TestPreDeployOutlivesItsWorkload checks a running command is not stopped
// because its workload left the server, only once it is overdue.
func TestPreDeployOutlivesItsWorkload(t *testing.T) {
	h := newHarness()
	h.preDeploy()
	h.rt.images["app:2"] = true
	spec := migrating("app:2")
	spec.PreDeploy.TimeoutSeconds = 60
	h.asked(1, 1, spec, runStep)
	h.pre(t)
	h.rt.takeCalls()

	h.desired = Desired{Known: true, Generation: 2}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
	h.rt.containers["c01"].Created = time.Now().Add(-2 * time.Minute).Unix()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "stop c01", "remove c01")
}

// TestPreDeployStartFailureIsFinal checks a command reported as not started
// is not started by a later pass, before dokd's answer arrives.
func TestPreDeployStartFailureIsFinal(t *testing.T) {
	h := newHarness()
	h.preDeploy()
	h.rt.images["app:2"] = true
	h.rt.failStart = map[string]bool{"app:2": true}
	h.asked(1, 1, migrating("app:2"), runStep)
	_ = h.pass(t)
	pre := h.status.GetWorkloads()[0].GetPreDeploy()
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED || !strings.HasPrefix(pre.GetMessage(), "could not start: ") {
		t.Fatalf("pre = %v", pre)
	}
	message := pre.GetMessage()
	h.rt.takeCalls()

	h.rt.failStart = nil
	_, pre = h.pre(t)
	assertCalls(t, h.rt.takeCalls())
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED || pre.GetMessage() != message {
		t.Fatalf("pre = %v", pre)
	}
	// The next deploy tries again.
	h.asked(2, 2, migrating("app:2"), runStep)
	_, pre = h.pre(t)
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_RUNNING {
		t.Fatalf("pre = %v", pre)
	}
}

// TestPreDeployChangeKeepsContainers checks changing only the command runs
// it without replacing the containers that serve.
func TestPreDeployChangeKeepsContainers(t *testing.T) {
	h := newHarness()
	h.preDeploy()
	h.rt.images["app:1"] = true
	h.set(1, web("app:1"))
	_ = h.pass(t)
	h.rt.takeCalls()

	h.asked(2, 2, migrating("app:1"), runStep)
	h.pre(t)
	h.end(t, "c02", 0)
	st, _ := h.pre(t)
	assertCalls(t, h.rt.takeCalls(), "create c02 dokforge-web-pre-deploy-2", "start c02")
	if st.GetContainerId() != "c01" || st.GetSpecHash() != migrating("app:1").Hash() {
		t.Fatalf("status = %v", st)
	}
}

func TestPreDeployCmd(t *testing.T) {
	for _, tc := range []struct {
		command    string
		entrypoint []string
		want       []string
	}{
		{"npm run migrate", nil, []string{"npm", "run", "migrate"}},
		{"npm run migrate && npm run seed", nil, []string{"/bin/sh", "-c", "npm run migrate && npm run seed"}},
		{"php artisan migrate", []string{"docker-entrypoint.sh"}, []string{"php", "artisan", "migrate"}},
		// Railpack's images start through a shell, which takes one argument.
		{"php artisan migrate", []string{"/bin/bash", "-c"}, []string{"php artisan migrate"}},
		{"a && b", []string{"/bin/sh", "-c"}, []string{"a && b"}},
	} {
		if got := preDeployCmd(tc.command, tc.entrypoint); !slices.Equal(got, tc.want) {
			t.Errorf("preDeployCmd(%q, %q) = %q, want %q", tc.command, tc.entrypoint, got, tc.want)
		}
	}
}
