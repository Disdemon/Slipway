package controlplane

import (
	"context"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestRunOnceAndWaitFor: an app's deploy waits for the service that sets it
// up, on another server or not, through a failure of it, and goes ahead once
// that has run; the setup is not rolled back, and runs again when deployed.
func TestRunOnceAndWaitFor(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	store := cp.store
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	put := func(spec workload.Spec) error {
		_, err := cp.PutService(ctx, "shop", "", spec, state.ServiceOptions{})
		return err
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	setup := workload.Spec{Name: "setup", Image: "setup:1", Once: &workload.Once{}}
	app := workload.Spec{Name: "app", Image: "app:1", WaitFor: []string{"setup"}}
	must(put(setup))
	must(put(app))
	get := func(name string) state.Service {
		t.Helper()
		svc, err := store.GetService(ctx, "shop", "", name)
		must(err)
		return svc
	}
	desired := func(name string) *agentv1.Workload {
		t.Helper()
		n, services, err := store.NodeServices(ctx, "n1")
		must(err)
		doc, _ := cp.placedState(ctx, n, services, nil, nil)
		for _, w := range doc.GetWorkloads() {
			if w.GetName() == get(name).WorkloadName() {
				return w
			}
		}
		return nil
	}
	agent := &agentService{cp: cp}
	// report has the agent say how the setup's latest deploy went, and that
	// the app runs unless it was told to wait.
	report := func(failed bool) {
		t.Helper()
		s, a := get("setup"), get("app")
		st := &agentv1.WorkloadStatus{Name: s.WorkloadName(), SpecHash: s.Workload().Hash(),
			State: agentv1.WorkloadState_WORKLOAD_STATE_FINISHED, FinishedDeploy: uint64(s.Deploy.Number)}
		if failed {
			st.State, st.FinishedDeploy = agentv1.WorkloadState_WORKLOAD_STATE_FAILED, 0
			st.FailedSpecHash, st.FailedDeploy, st.FailedMessage = st.SpecHash, uint64(s.Deploy.Number), "it exited with code 1"
		}
		req := &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{st,
			{Name: a.WorkloadName(), SpecHash: a.Workload().Hash(), State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING}}}
		_, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, "n1"), req)
		must(err)
	}
	expect := func(name string, status state.DeployStatus, number int, waiting string) {
		t.Helper()
		svc := get(name)
		if svc.Deploy.Status != status || svc.Deploy.Number != number || svc.WaitingFor() != waiting {
			t.Fatalf("%s: deploy #%d %s, waiting %q; want #%d %s, %q", name, svc.Deploy.Number, svc.Deploy.Status, svc.WaitingFor(), number, status, waiting)
		}
		if w := desired(name); w.GetWaiting() != waiting || w.GetOnceDone() != (name == "setup" && status != state.DeployPending) {
			t.Fatalf("%s is told %q, done %v", name, w.GetWaiting(), w.GetOnceDone())
		}
	}

	expect("app", state.DeployPending, 1, "waiting for setup")
	expect("setup", state.DeployPending, 1, "")
	report(true)
	expect("setup", state.DeployFailed, 1, "")
	expect("app", state.DeployPending, 1, "waiting for setup, which failed")

	// Deployed again, it runs well, and the app follows by itself.
	before, _, err := store.NodeServices(ctx, "n1")
	must(err)
	_, err = cp.Redeploy(ctx, "shop", "", "setup")
	must(err)
	expect("app", state.DeployPending, 1, "waiting for setup")
	report(false)
	expect("setup", state.DeploySucceeded, 2, "")
	after, _, err := store.NodeServices(ctx, "n1")
	must(err)
	if after.Generation <= before.Generation+1 { // the redeploy, then the release
		t.Errorf("the server was not told that the app may start: generation %d, was %d", after.Generation, before.Generation)
	}
	expect("app", state.DeployPending, 1, "")
	report(false)
	expect("app", state.DeploySucceeded, 1, "")

	// A failure after a success rolls nothing back.
	setup.Image = "setup:2"
	must(put(setup))
	report(true)
	expect("setup", state.DeployFailed, 3, "")
	expect("app", state.DeploySucceeded, 1, "") // it runs already
	// Without the service, nothing is left to wait for.
	app.Image = "app:2"
	must(put(app))
	expect("app", state.DeployPending, 2, "waiting for setup, which failed")
	must(cp.DeleteService(ctx, "shop", "", "setup"))
	expect("app", state.DeployPending, 2, "")

	// What cannot be.
	must(put(setup))
	for want, err := range map[string]error{
		"wait for each other": put(workload.Spec{Name: "setup", Image: "setup:2", Once: &workload.Once{}, WaitFor: []string{"app"}}),
		"app waits for app":   put(workload.Spec{Name: "app", Image: "app:2", WaitFor: []string{"app"}}),
		"publishes no server": put(workload.Spec{Name: "x", Image: "x:1", Once: &workload.Once{}, Ports: []workload.Port{{HostPort: 1, ContainerPort: 1}}}),
		"cannot have a domain": func() error {
			_, err := cp.PutService(ctx, "shop", "", setup, state.ServiceOptions{Domains: []state.Domain{{Host: "a.example.com"}}})
			return err
		}(),
		"runs once per deploy": func() error { _, err := cp.ScaleService(ctx, "shop", "", "setup", 2); return err }(),
		"no service nobody": func() error {
			_, err := cp.ChangeSettings(ctx, "shop", "", "app", state.SettingsChange{WaitFor: &[]string{"nobody"}})
			return err
		}(),
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", want, err)
		}
	}

	// Whom it waits for is changed without a deploy.
	v, err := cp.ChangeSettings(ctx, "shop", "", "app", state.SettingsChange{WaitFor: &[]string{}})
	must(err)
	if v.Deploy.Number != 2 || len(get("app").Spec.WaitFor) != 0 {
		t.Errorf("deploy #%d, waits for %q", v.Deploy.Number, get("app").Spec.WaitFor)
	}
	// An agent that would run it for ever does not get it.
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, false)
	if w := desired("setup"); w != nil {
		t.Errorf("an old agent got %v", w)
	}
}
