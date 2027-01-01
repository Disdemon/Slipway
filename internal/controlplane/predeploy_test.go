package controlplane

import (
	"context"
	"slices"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestPreDeployFlow runs a replicated service with a pre-deploy command:
// only the first replica's server runs it, nothing is rolled out or settled
// until it succeeds, a failure ends the deploy and rolls back without
// running it again, and a redeploy waits for it too.
func TestPreDeployFlow(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	store := cp.store
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 2}); err != nil {
		t.Fatal(err)
	}
	nodes := []string{"n1", "n2"}
	for i, id := range nodes {
		if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: id, EnrolledAt: now.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		cp.hub.subscribe(id, now, true, true, true, true, true, true, true, true, true, true)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	migrate := &workload.PreDeploy{Command: "npm run migrate"}
	put := func(image string) {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: image, PreDeploy: migrate},
			state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	put("app:1")
	if _, err := cp.ScaleService(ctx, "shop", "", "web", 2); err != nil {
		t.Fatal(err)
	}
	get := func() state.Service {
		t.Helper()
		svc, err := store.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	// steps gives each replica's step, by ordinal.
	steps := func() []agentv1.PreDeployStep {
		t.Helper()
		out := make([]agentv1.PreDeployStep, 2)
		for _, p := range get().Placements() {
			n, services, err := store.NodeServices(ctx, p.NodeID)
			if err != nil {
				t.Fatal(err)
			}
			w := get().AsReplica(p.Ordinal, p.NodeID).WorkloadName()
			doc, _ := cp.placedState(ctx, n, services, nil, nil)
			for _, d := range doc.GetWorkloads() {
				if d.GetName() == w {
					out[p.Ordinal-1] = d.GetPreDeployStep()
				}
			}
		}
		return out
	}
	const (
		none   = agentv1.PreDeployStep_PRE_DEPLOY_STEP_UNSPECIFIED
		run    = agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN
		wait   = agentv1.PreDeployStep_PRE_DEPLOY_STEP_WAIT
		failed = agentv1.PreDeployStep_PRE_DEPLOY_STEP_FAILED
	)
	expectSteps := func(want ...agentv1.PreDeployStep) {
		t.Helper()
		if got := steps(); !slices.Equal(got, want) {
			t.Fatalf("steps = %v, want %v", got, want)
		}
	}
	agent := &agentService{cp: cp}
	// report sends each node's replica as running the spec hash given, with
	// the pre-deploy status for the node that has replica 1.
	report := func(current bool, pre *agentv1.PreDeployStatus) {
		t.Helper()
		svc := get()
		for _, p := range svc.Placements() {
			w := svc.AsReplica(p.Ordinal, p.NodeID).Workload()
			st := &agentv1.WorkloadStatus{Name: w.Name, State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: "old"}
			if current {
				st.SpecHash = w.Hash()
			}
			if p.Ordinal == 1 {
				st.PreDeploy = pre
			}
			req := &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{st}}
			if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, p.NodeID), req); err != nil {
				t.Fatal(err)
			}
		}
	}
	ran := func(state agentv1.PreDeployState, message, output string) *agentv1.PreDeployStatus {
		return &agentv1.PreDeployStatus{Deploy: uint64(get().Deploy.Number), State: state, Message: message, Output: output}
	}
	succeeded := func() *agentv1.PreDeployStatus {
		return ran(agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED, "", "migrated\n")
	}
	expectDeploy := func(status state.DeployStatus, pre state.PreDeployStatus) state.Service {
		t.Helper()
		svc := get()
		if svc.Deploy.Status != status || svc.Deploy.PreDeploy != pre {
			t.Fatalf("deploy #%d is %q (%q), pre-deploy %q; want %q, %q",
				svc.Deploy.Number, svc.Deploy.Status, svc.Deploy.Message, svc.Deploy.PreDeploy, status, pre)
		}
		return svc
	}

	// The first deploy: replica 1 runs the command, replica 2 waits.
	expectSteps(run, wait)
	report(true, ran(agentv1.PreDeployState_PRE_DEPLOY_STATE_RUNNING, "", ""))
	expectDeploy(state.DeployPending, "")
	// A status of another deploy says nothing about this one.
	report(true, &agentv1.PreDeployStatus{Deploy: 99, State: agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED})
	expectDeploy(state.DeployPending, "")
	report(false, succeeded())
	expectDeploy(state.DeployPending, state.PreDeploySucceeded)
	expectSteps(none, none)
	report(true, nil)
	first := expectDeploy(state.DeploySucceeded, state.PreDeploySucceeded)
	log, err := cp.GetPreDeployLog(ctx, "shop", "", "web", first.Deploy.Number)
	if err != nil || log.Output != "migrated\n" || log.Command != "npm run migrate" || log.Status != state.PreDeploySucceeded {
		t.Fatalf("log = %+v, %v", log, err)
	}

	// A failing migration ends the deploy and rolls back; the rollback does
	// not run it again.
	put("app:2")
	expectSteps(run, wait)
	report(false, ran(agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED, "exited with code 1", "boom\n"))
	rolled := get()
	if !rolled.Deploy.Automatic || rolled.Spec.Image != "app:1" {
		t.Fatalf("after the failure: deploy %+v, image %s", rolled.Deploy, rolled.Spec.Image)
	}
	expectSteps(none, none)
	bad, err := store.GetDeploy(ctx, "shop", "", "web", first.Deploy.Number+1)
	if err != nil || bad.Status != state.DeployFailed || bad.Message != "pre-deploy command exited with code 1" || bad.PreDeploy != state.PreDeployFailed {
		t.Fatalf("failed deploy = %+v, %v", bad, err)
	}
	if log, err := cp.GetPreDeployLog(ctx, "shop", "", "web", bad.Number); err != nil || log.Output != "boom\n" {
		t.Fatalf("failed log = %+v, %v", log, err)
	}
	report(true, nil)
	expectDeploy(state.DeploySucceeded, "")

	// A redeploy of what already runs still waits for the command.
	if _, err := cp.Redeploy(ctx, "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	expectSteps(run, wait)
	report(true, nil)
	expectDeploy(state.DeployPending, "")
	report(true, succeeded())
	report(true, nil)
	expectDeploy(state.DeploySucceeded, state.PreDeploySucceeded)

	// Removing the command deploys without one.
	if _, err := cp.SetPreDeploy(ctx, "shop", "", "web", nil); err != nil {
		t.Fatal(err)
	}
	expectSteps(none, none)
	deploys, err := cp.ListDeploys(ctx, "shop", "", "web")
	if err != nil || !slices.Contains(deploys[0].Changes, "removed pre-deploy command") {
		t.Fatalf("changes = %v, %v", deploys[0].Changes, err)
	}

	// With nothing to roll back to, a failed command holds the service back.
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "worker", Image: "app:1", PreDeploy: migrate},
		state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	worker, err := store.GetService(ctx, "shop", "", "worker")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, worker.NodeID), &agentv1.ReportStatusRequest{
		Workloads: []*agentv1.WorkloadStatus{{Name: worker.WorkloadName(), PreDeploy: &agentv1.PreDeployStatus{
			Deploy: uint64(worker.Deploy.Number), State: agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED, Message: "exited with code 2"}}}}); err != nil {
		t.Fatal(err)
	}
	worker, err = store.GetService(ctx, "shop", "", "worker")
	if err != nil || worker.Deploy.Status != state.DeployFailed || preDeployStep(worker) != failed {
		t.Fatalf("worker = %+v, %v, %v", worker.Deploy, preDeployStep(worker), err)
	}

	// A database DokForge runs takes no command.
	_, err = cp.PutService(ctx, "shop", "", workload.Spec{Name: "db", PreDeploy: migrate},
		state.ServiceOptions{Database: &state.Database{Engine: state.EnginePostgres}})
	if err == nil {
		t.Fatal("a database took a pre-deploy command")
	}
}

// predeployCluster is a control plane with connected servers; old names those
// whose agent runs no pre-deploy commands.
func predeployCluster(t *testing.T, now *time.Time, nodes []string, old ...string) (*ControlPlane, map[string]*subscription) {
	t.Helper()
	cp := newControlPlane(t, func() time.Time { return *now })
	ctx := context.Background()
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: *now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: len(nodes)}); err != nil {
		t.Fatal(err)
	}
	subs := map[string]*subscription{}
	for i, id := range nodes {
		if _, err := cp.store.EnrollNode(ctx, "tok", "s", *now, state.Node{ID: id, Hostname: "host-" + id,
			EnrolledAt: now.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		subs[id] = cp.hub.subscribe(id, *now, !slices.Contains(old, id), true, true, true, true, true, true, true, true, true)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	return cp, subs
}

// given is what a node is sent, as its stream works it out.
func given(t *testing.T, cp *ControlPlane, nodeID string) map[string]*agentv1.Workload {
	t.Helper()
	ctx := context.Background()
	for {
		node, services, err := cp.store.NodeServices(ctx, nodeID)
		if err != nil {
			t.Fatal(err)
		}
		if cp.refuseOldAgents(ctx, services) {
			continue
		}
		doc, _ := cp.placedState(ctx, node, services, nil, nil)
		out := map[string]*agentv1.Workload{}
		for _, w := range doc.GetWorkloads() {
			out[w.GetName()] = w
		}
		return out
	}
}

func putWeb(t *testing.T, cp *ControlPlane, name, image string, pre *workload.PreDeploy) state.Service {
	t.Helper()
	ctx := context.Background()
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: image, PreDeploy: pre},
		state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	return service(t, cp, name)
}

func service(t *testing.T, cp *ControlPlane, name string) state.Service {
	t.Helper()
	svc, err := cp.store.GetService(context.Background(), "shop", "", name)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// TestPreDeployOldAgent checks a server whose agent runs no pre-deploy
// command is never given a version that waits for one.
func TestPreDeployOldAgent(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"}, "n1")
	ctx := context.Background()
	migrate := &workload.PreDeploy{Command: "npm run migrate"}

	// A deploy without a command is as ever.
	web := putWeb(t, cp, "web", "app:1", nil)
	name := web.WorkloadName()
	if w := given(t, cp, "n1")[name]; w.GetImage() != workload.NormalizeImage("app:1") {
		t.Fatalf("given %v", w)
	}
	cp.finishDeploy(ctx, service(t, cp, "web"), state.DeploySucceeded, "")

	// Were it still waiting, what runs would be held as it is.
	web = putWeb(t, cp, "web", "app:2", migrate)
	node, services, err := cp.store.NodeServices(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if doc, _ := cp.placedState(ctx, node, services, nil, nil); !doc.GetWorkloads()[0].GetHold() {
		t.Fatalf("not held: %v", doc.GetWorkloads()[0])
	}

	// The deploy fails before the server hears of it, and rolls back.
	if w := given(t, cp, "n1")[name]; w.GetImage() != workload.NormalizeImage("app:1") || w.GetPreDeploy() != nil {
		t.Fatalf("given %v", w)
	}
	bad, err := cp.store.GetDeploy(ctx, "shop", "", "web", web.Deploy.Number)
	if err != nil || bad.Status != state.DeployFailed ||
		bad.Message != "server host-n1 runs an agent too old for pre-deploy commands; upgrade it, then deploy again" {
		t.Fatalf("%+v, %v", bad, err)
	}

	// With no version to keep, the service is left out.
	worker := putWeb(t, cp, "worker", "app:1", migrate)
	if w, ok := given(t, cp, "n1")[worker.WorkloadName()]; ok {
		t.Fatalf("given %v", w)
	}
	if got := service(t, cp, "worker").Deploy.Status; got != state.DeployFailed {
		t.Fatalf("worker's deploy is %s", got)
	}
}

// TestPreDeployRunnerStays checks the replica handed a command keeps it until
// its server has been gone for longer than the command may run.
func TestPreDeployRunnerStays(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	cp, subs := predeployCluster(t, &now, []string{"n1", "n2", "n3"})
	ctx := context.Background()
	migrate := &workload.PreDeploy{Command: "npm run migrate"}
	putWeb(t, cp, "web", "app:1", migrate)
	if _, err := cp.ScaleService(ctx, "shop", "", "web", 2); err != nil {
		t.Fatal(err)
	}
	svc := service(t, cp, "web")
	runner := svc.Placements()[0].NodeID
	name := svc.WorkloadName()
	const run = agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN
	if got := given(t, cp, runner)[name].GetPreDeployStep(); got != run {
		t.Fatalf("step %v", got)
	}
	if got := service(t, cp, "web").PreDeployRunner(); got != 1 {
		t.Fatalf("runner %d", got)
	}

	// A newer deploy runs its command on the same server.
	putWeb(t, cp, "web", "app:2", migrate)
	if svc := service(t, cp, "web"); svc.Deploy.PreDeployNode != runner || svc.PreDeployRunner() != 1 {
		t.Fatalf("after a newer deploy: %+v", svc.Deploy)
	}

	// The server goes offline: past ReplicaFailover its replica stays put.
	cp.hub.unsubscribe(subs[runner], now)
	now = now.Add(ReplicaFailover + time.Second)
	cp.sweepReplicas(ctx)
	if got := service(t, cp, "web").Placements()[0].NodeID; got != runner {
		t.Fatalf("moved to %q while its command may run", got)
	}
	for _, p := range service(t, cp, "web").Placements()[1:] {
		for _, w := range given(t, cp, p.NodeID) {
			if w.GetPreDeployStep() == run {
				t.Fatalf("%s runs it too", p.NodeID)
			}
		}
	}

	// Past the command's timeout it moves, and the new server runs it.
	now = now.Add(workload.DefaultPreDeployTimeout * time.Second)
	cp.sweepReplicas(ctx)
	moved := service(t, cp, "web")
	to := moved.Placements()[0].NodeID
	if to == runner || to == "" {
		t.Fatalf("still on %q", to)
	}
	if got := given(t, cp, to)[name].GetPreDeployStep(); got != run {
		t.Fatalf("step on the new server %v", got)
	}
}
