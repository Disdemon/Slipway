package controlplane

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestDecideCronHold(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	svc := func(status state.DeployStatus, pre state.PreDeployStatus, automatic bool) state.Service {
		s := state.Service{}
		if !automatic {
			s.Spec.PreDeploy = &workload.PreDeploy{Command: "migrate", TimeoutSeconds: 120}
		}
		s.Deploy = state.DeploySummary{Number: 2, Status: status, PreDeploy: pre, Automatic: automatic}
		return s
	}
	pending := svc(state.DeployPending, "", false)
	for _, c := range []struct {
		name           string
		svc            state.Service
		held, released *time.Time
		expired        bool
		wait           cronWait
		want           cronHold
	}{
		{name: "no pre-deploy command", svc: state.Service{}},
		{name: "command due", svc: pending, want: cronHold{hold: true}},
		{name: "still in time", svc: pending, held: ago(119 * time.Second), want: cronHold{hold: true}},
		{name: "waited as long as it may", svc: pending, held: ago(2 * time.Minute), want: cronHold{serving: true, expired: true}},
		{name: "gave up before", svc: pending, held: ago(time.Hour), released: ago(time.Minute), expired: true, want: cronHold{serving: true}},
		// Let go when an earlier command succeeded, and not started since.
		{name: "a newer command", svc: pending, held: ago(time.Hour), released: ago(time.Hour), want: cronHold{hold: true}},
		{name: "succeeded", svc: svc(state.DeployPending, state.PreDeploySucceeded, false), held: ago(time.Minute)},
		{name: "failed, nothing to roll back to", svc: svc(state.DeployFailed, state.PreDeployFailed, false), want: cronHold{serving: true}},
		{name: "failed, not ended yet", svc: svc(state.DeployPending, state.PreDeployFailed, false), want: cronHold{serving: true}},
		{name: "rolled back, had waited", svc: svc(state.DeployPending, "", true), held: ago(time.Minute), want: cronHold{serving: true}},
		{name: "rolled back, had not", svc: svc(state.DeployPending, "", true)},
		{name: "the job has waited for it", svc: pending, wait: cronWait{since: ago(2 * time.Minute)}, want: cronHold{serving: true, expired: true}},
		{name: "the job gave up on it", svc: pending, wait: cronWait{since: ago(time.Second), expired: true}, want: cronHold{serving: true, expired: true}},
		{name: "the job has waited a while", svc: pending, held: ago(time.Second), wait: cronWait{since: ago(time.Minute)}, want: cronHold{hold: true}},
		{name: "held for an earlier deploy too long", svc: pending, held: ago(time.Hour), want: cronHold{serving: true, expired: true}},
	} {
		if got := decideCronHold(c.svc, c.held, c.released, c.expired, c.wait, now); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// TestCronRunsWaitForPreDeploy: a cron run of a service whose pre-deploy
// command is running waits for it, then starts on the new image if it
// succeeds, and on the old one if it fails or takes too long.
func TestCronRunsWaitForPreDeploy(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 2, 0, 0, time.UTC)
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
	deploy := func(image string, timeout int) {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: image,
			PreDeploy: &workload.PreDeploy{Command: "migrate", TimeoutSeconds: timeout}}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	// desired is the node's desired state as the agent gets it.
	desired := func() ([]*agentv1.CronRun, string) {
		t.Helper()
		n, services, err := store.NodeServices(ctx, "n1")
		if err != nil {
			t.Fatal(err)
		}
		runs, err := store.ActiveCronRuns(ctx, "n1")
		if err != nil {
			t.Fatal(err)
		}
		doc, services := cp.placedState(ctx, n, services, nil, nil)
		return cp.cronState(ctx, services, runs), doc.GetWorkloads()[0].GetImage()
	}
	expectRun := func(hold, serving bool, image string) {
		t.Helper()
		runs, got := desired()
		if len(runs) != 1 || runs[0].GetHold() != hold || runs[0].GetServing() != serving || got != image {
			t.Fatalf("runs = %v of %s, want hold %v serving %v of %s", runs, got, hold, serving, image)
		}
	}
	agent := &agentService{cp: cp}
	node := context.WithValue(ctx, nodeIDKey{}, "n1")
	preDeployed := func(st agentv1.PreDeployState, message string) {
		t.Helper()
		svc, err := store.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		w := svc.Workload()
		req := &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: w.Name, SpecHash: w.Hash(),
			State:     agentv1.WorkloadState_WORKLOAD_STATE_RUNNING,
			PreDeploy: &agentv1.PreDeployStatus{Deploy: uint64(svc.Deploy.Number), State: st, Message: message}}}}
		if _, err := agent.ReportStatus(node, req); err != nil {
			t.Fatal(err)
		}
	}
	finishRun := func(number uint64, job string) {
		t.Helper()
		for _, st := range []agentv1.CronRunState{agentv1.CronRunState_CRON_RUN_STATE_RUNNING, agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED} {
			if _, err := agent.ReportStatus(node, &agentv1.ReportStatusRequest{CronRuns: []*agentv1.CronRunStatus{
				{JobId: job, Number: number, State: st}}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	sweep := func() {
		t.Helper()
		if err := cp.sweepCron(ctx); err != nil {
			t.Fatal(err)
		}
	}
	get := func(number int) state.CronRun {
		t.Helper()
		r, err := cp.GetCronRun(ctx, "shop", "", "web", "tick", number)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	expectNote := func(number int, status state.CronRunStatus, want ...string) state.CronRun {
		t.Helper()
		r := get(number)
		if r.Status != status {
			t.Fatalf("run #%d is %q (%s), want %q", number, r.Status, r.Message, status)
		}
		for _, w := range want {
			if !strings.Contains(r.Hold, w) {
				t.Fatalf("run #%d says %q, want %q in it", number, r.Hold, w)
			}
		}
		return r
	}

	deploy("app:1", 1800)
	preDeployed(agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED, "")
	if _, err := cp.CreateCronJob(ctx, "shop", "", "web", CronJobRequest{Name: "tick", Schedule: "*/5 * * * *", Command: "tick",
		TimeoutSeconds: 60}); err != nil {
		t.Fatal(err)
	}

	// A run due while the command runs waits for it, however long within the
	// command's timeout: it is late, not missed.
	deploy("app:2", 1800)
	now = time.Date(2026, 12, 13, 10, 5, 0, 0, time.UTC)
	sweep()
	expectRun(true, false, "app:2")
	first := expectNote(1, state.CronQueued, "waiting for the pre-deploy command of deploy #2")
	if first.HeldAt == nil || !first.HeldAt.Equal(now) || first.HeldDeploy != 2 {
		t.Fatalf("held: %+v", first)
	}
	jobs, err := store.ActiveCronRuns(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	job := jobs[0].JobID

	// The next time passes while it waits: skipped by the job's overlap
	// policy, which alerts no one.
	for _, minute := range []int{10, 15, 20} {
		now = time.Date(2026, 12, 13, 10, minute, 0, 0, time.UTC)
		sweep()
	}
	expectNote(1, state.CronQueued, "waiting")
	runs, err := cp.ListCronRuns(ctx, "shop", "", "web", "tick")
	if err != nil {
		t.Fatal(err)
	}
	if skipped := runs[0]; skipped.Status != state.CronSkipped || !strings.Contains(skipped.Message, "run #1 was waiting for the pre-deploy command") {
		t.Fatalf("skipped: %+v", skipped)
	}
	if err := checkAndSend(cp); err != nil {
		t.Fatal(err)
	}
	if alerts, err := cp.ListAlerts(ctx, true, nil); err != nil || len(alerts) != 0 {
		t.Fatalf("alerts: %+v %v", alerts, err)
	}
	if _, err := cp.RunCronJob(ctx, "shop", "", "web", "tick"); err == nil || !strings.Contains(err.Error(), "waiting for the pre-deploy command") {
		t.Fatalf("run now: %v", err)
	}

	// The command succeeds: it starts on the new version.
	preDeployed(agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED, "")
	expectRun(false, false, "app:2")
	expectNote(1, state.CronQueued, "waited 15m0s", "deploy #2, which succeeded")
	// It has its whole timeout from when it starts.
	now = now.Add(time.Minute)
	finishRun(1, job)
	if r := expectNote(1, state.CronSucceeded, "which succeeded"); !r.StartedAt.Equal(now) {
		t.Fatalf("started at %v, want %v", r.StartedAt, now)
	}

	// The command fails: the run starts on what still serves.
	deploy("app:3", 1800)
	manual, err := cp.RunCronJob(ctx, "shop", "", "web", "tick")
	if err != nil {
		t.Fatal(err)
	}
	expectRun(true, false, "app:3")
	preDeployed(agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED, "exited with code 1")
	expectRun(false, true, "app:2")
	expectNote(manual.Number, state.CronQueued, "deploy #3, which did not succeed", "still serving")
	finishRun(uint64(manual.Number), job)

	// The command takes too long: the run starts anyway, on what serves.
	deploy("app:4", 120)
	manual, err = cp.RunCronJob(ctx, "shop", "", "web", "tick")
	if err != nil {
		t.Fatal(err)
	}
	expectRun(true, false, "app:4")
	now = now.Add(119 * time.Second)
	sweep()
	expectRun(true, false, "app:4")
	before, _, err := store.NodeServices(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	sweep()
	after, _, err := store.NodeServices(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if after.Generation <= before.Generation {
		t.Fatal("the server was not told to start the run")
	}
	expectRun(false, true, "app:4")
	expectNote(manual.Number, state.CronQueued, "waited 2m0s", "as long as it may run")
	// Still waiting for that command, it stays let go.
	sweep()
	expectRun(false, true, "app:4")
	// Its server now has the usual time to start it.
	now = now.Add(state.CronStartDeadline - time.Second)
	sweep()
	expectNote(manual.Number, state.CronQueued)
	now = now.Add(2 * time.Second)
	sweep()
	if r := get(manual.Number); r.Status != state.CronMissed {
		t.Fatalf("run: %+v", r)
	}
}

// holdRig is shop/web on n1, deployed once, with a pre-deploy command.
type holdRig struct {
	t     *testing.T
	cp    *ControlPlane
	now   time.Time
	agent *agentService
}

// newHoldRig connects n1 with an agent that holds cron runs back, or not.
func newHoldRig(t *testing.T, cronHold bool) *holdRig {
	t.Helper()
	g := &holdRig{t: t, now: time.Date(2026, 12, 13, 10, 2, 0, 0, time.UTC)}
	g.cp = newControlPlane(t, func() time.Time { return g.now })
	g.agent = &agentService{cp: g.cp}
	ctx := context.Background()
	if err := g.cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: g.now,
		ExpiresAt: g.now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cp.store.EnrollNode(ctx, "tok", "s", g.now, state.Node{ID: "n1", EnrolledAt: g.now}); err != nil {
		t.Fatal(err)
	}
	g.cp.hub.subscribe("n1", g.now, true, cronHold, true, true, true, true, true, true, true, true)
	if _, err := g.cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	g.deploy("app:1")
	g.preDeployed(agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED)
	return g
}

// job adds web's cron job tick, which its schedule does not reach by itself.
func (g *holdRig) job(overlap string) {
	g.t.Helper()
	if _, err := g.cp.CreateCronJob(context.Background(), "shop", "", "web", CronJobRequest{Name: "tick", Schedule: "0 0 1 1 *",
		Command: "tick", Overlap: overlap}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *holdRig) deploy(image string) {
	g.t.Helper()
	if _, err := g.cp.PutService(context.Background(), "shop", "", workload.Spec{Name: "web", Image: image,
		PreDeploy: &workload.PreDeploy{Command: "migrate", TimeoutSeconds: 600}}, state.ServiceOptions{}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *holdRig) preDeployed(st agentv1.PreDeployState) {
	g.t.Helper()
	svc, err := g.cp.store.GetService(context.Background(), "shop", "", "web")
	if err != nil {
		g.t.Fatal(err)
	}
	w := svc.Workload()
	g.report(&agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: w.Name, SpecHash: w.Hash(),
		State:     agentv1.WorkloadState_WORKLOAD_STATE_RUNNING,
		PreDeploy: &agentv1.PreDeployStatus{Deploy: uint64(svc.Deploy.Number), State: st}}}})
}

func (g *holdRig) report(req *agentv1.ReportStatusRequest) {
	g.t.Helper()
	if _, err := g.agent.ReportStatus(context.WithValue(context.Background(), nodeIDKey{}, "n1"), req); err != nil {
		g.t.Fatal(err)
	}
}

// finish reports the node's run number as started and ended.
func (g *holdRig) finish(number int, end agentv1.CronRunState) {
	g.t.Helper()
	runs, err := g.cp.store.ActiveCronRuns(context.Background(), "n1")
	if err != nil || len(runs) == 0 {
		g.t.Fatalf("active runs: %v %v", runs, err)
	}
	for _, st := range []agentv1.CronRunState{agentv1.CronRunState_CRON_RUN_STATE_RUNNING, end} {
		g.report(&agentv1.ReportStatusRequest{CronRuns: []*agentv1.CronRunStatus{
			{JobId: runs[0].JobID, Number: uint64(number), State: st, ExitCode: 1}}})
	}
}

func (g *holdRig) runNow() int {
	g.t.Helper()
	r, err := g.cp.RunCronJob(context.Background(), "shop", "", "web", "tick")
	if err != nil {
		g.t.Fatal(err)
	}
	return r.Number
}

// desired is the cron runs the node is given now.
func (g *holdRig) desired() []*agentv1.CronRun {
	g.t.Helper()
	ctx := context.Background()
	n, services, err := g.cp.store.NodeServices(ctx, "n1")
	if err != nil {
		g.t.Fatal(err)
	}
	runs, err := g.cp.store.ActiveCronRuns(ctx, "n1")
	if err != nil {
		g.t.Fatal(err)
	}
	_, services = g.cp.placedState(ctx, n, services, nil, nil)
	return g.cp.cronState(ctx, services, runs)
}

func (g *holdRig) expect(number int, hold, serving bool) {
	g.t.Helper()
	runs := g.desired()
	if len(runs) != 1 || runs[0].GetNumber() != uint64(number) || runs[0].GetHold() != hold || runs[0].GetServing() != serving {
		g.t.Fatalf("runs = %v, want #%d hold %v serving %v", runs, number, hold, serving)
	}
}

func (g *holdRig) sweep() {
	g.t.Helper()
	if err := g.cp.sweepCron(context.Background()); err != nil {
		g.t.Fatal(err)
	}
}

func (g *holdRig) get(number int) state.CronRun {
	g.t.Helper()
	r, err := g.cp.GetCronRun(context.Background(), "shop", "", "web", "tick", number)
	if err != nil {
		g.t.Fatal(err)
	}
	return r
}

// TestCronWaitLimitIsPerJobAndDeploy: once a job has waited as long as it
// may for a deploy's command, the runs that replace or follow the waiting one
// do not start the wait again. A newer deploy does.
func TestCronWaitLimitIsPerJobAndDeploy(t *testing.T) {
	for _, overlap := range []string{state.OverlapReplace, state.OverlapQueue} {
		t.Run(overlap, func(t *testing.T) {
			g := newHoldRig(t, true)
			g.job(overlap)
			g.deploy("app:2")
			first := g.runNow()
			g.expect(first, true, false)
			g.now = g.now.Add(5 * time.Minute)
			second := g.runNow()
			// Replacing, the new run waits in the old one's place; queued, it
			// waits behind it.
			current := first
			if overlap == state.OverlapReplace {
				current = second
			}
			g.expect(current, true, false)
			g.now = g.now.Add(5 * time.Minute)
			g.sweep()
			g.expect(current, false, true)
			next := second
			if overlap == state.OverlapReplace {
				next = g.runNow()
			} else {
				g.finish(current, agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
			}
			g.expect(next, false, true)
			if r := g.get(next); !strings.Contains(r.Hold, "did not wait again") || !r.HoldExpired {
				t.Fatalf("run #%d: %+v", next, r)
			}
			g.finish(next, agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)

			g.deploy("app:3")
			g.expect(g.runNow(), true, false)
		})
	}
}

// TestCronAlertsThroughAHold: a tick skipped behind a waiting run says
// nothing and ends what an older run said; the waiting run still alerts.
func TestCronAlertsThroughAHold(t *testing.T) {
	g := newHoldRig(t, true)
	g.job(state.OverlapSkip)
	ctx := context.Background()
	alerting := func() []int {
		t.Helper()
		alerts, err := g.cp.store.CronAlerts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []int
		for _, a := range alerts {
			out = append(out, a.Run.Number)
		}
		return out
	}
	// skip makes the schedule come due while a run is going.
	skip := func() {
		t.Helper()
		j, err := g.cp.store.GetCronJob(ctx, "shop", "", "web", "tick")
		if err != nil {
			t.Fatal(err)
		}
		at := *j.NextAt
		if _, err := g.cp.store.ScheduleCronJob(ctx, j.ID, state.CronPlan{Due: at, RunAt: &at, Next: j.NextAt}, g.now); err != nil {
			t.Fatal(err)
		}
	}
	old := g.runNow()
	g.finish(old, agentv1.CronRunState_CRON_RUN_STATE_FAILED)
	if got := alerting(); !slices.Equal(got, []int{old}) {
		t.Fatalf("alerting: %v", got)
	}

	g.now = g.now.Add(time.Minute)
	g.deploy("app:2")
	held := g.runNow()
	g.expect(held, true, false)
	// The waiting run alone leaves the old failure standing.
	if got := alerting(); !slices.Equal(got, []int{old}) {
		t.Fatalf("alerting: %v", got)
	}
	g.now = g.now.Add(time.Minute)
	skip()
	if got := alerting(); len(got) != 0 {
		t.Fatalf("alerting through the hold: %v", got)
	}

	g.now = g.now.Add(time.Minute)
	g.preDeployed(agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED)
	g.finish(held, agentv1.CronRunState_CRON_RUN_STATE_FAILED)
	if got := alerting(); !slices.Equal(got, []int{held}) {
		t.Fatalf("alerting after the held run failed: %v", got)
	}
}

// TestCronHoldOldAgent: an agent that does not hold runs back is not given
// one it would start on the new version before it may.
func TestCronHoldOldAgent(t *testing.T) {
	g := newHoldRig(t, false)
	g.job(state.OverlapSkip)
	g.deploy("app:2")
	number := g.runNow()
	if runs := g.desired(); len(runs) != 0 {
		t.Fatalf("given: %v", runs)
	}
	// However long the command takes, it waits, and is not missed.
	g.now = g.now.Add(time.Hour)
	g.sweep()
	if runs := g.desired(); len(runs) != 0 {
		t.Fatalf("given: %v", runs)
	}
	if r := g.get(number); r.Status != state.CronQueued || r.ReleasedAt != nil {
		t.Fatalf("run: %+v", r)
	}
	g.preDeployed(agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED)
	g.expect(number, false, false)
	g.finish(number, agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)

	// Rolled back, the workload's image is the one that serves.
	g.deploy("app:3")
	number = g.runNow()
	if runs := g.desired(); len(runs) != 0 {
		t.Fatalf("given: %v", runs)
	}
	g.preDeployed(agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED)
	g.expect(number, false, true)
}

// TestCronHoldNoEarlierVersionOldAgent: with nothing to roll back to, an agent
// that cannot run the serving image is given nothing, and the run is missed.
func TestCronHoldNoEarlierVersionOldAgent(t *testing.T) {
	g := newHoldRig(t, false)
	ctx := context.Background()
	if _, err := g.cp.PutService(ctx, "shop", "", workload.Spec{Name: "api", Image: "api:1",
		PreDeploy: &workload.PreDeploy{Command: "migrate"}}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cp.CreateCronJob(ctx, "shop", "", "api", CronJobRequest{Name: "tick", Schedule: "@yearly", Command: "tick"}); err != nil {
		t.Fatal(err)
	}
	svc, err := g.cp.store.GetService(ctx, "shop", "", "api")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.cp.RunCronJob(ctx, "shop", "", "api", "tick"); err != nil {
		t.Fatal(err)
	}
	g.report(&agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: svc.WorkloadName(),
		PreDeploy: &agentv1.PreDeployStatus{Deploy: 1, State: agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED}}}})
	if runs := g.desired(); len(runs) != 0 {
		t.Fatalf("given: %v", runs)
	}
	g.now = g.now.Add(state.CronStartDeadline + time.Second)
	g.sweep()
	r, err := g.cp.GetCronRun(ctx, "shop", "", "api", "tick", 1)
	if err != nil || r.Status != state.CronMissed {
		t.Fatalf("run: %+v %v", r, err)
	}
}
