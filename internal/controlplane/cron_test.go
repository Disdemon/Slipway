package controlplane

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

func TestPlanCron(t *testing.T) {
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	every := state.CronJob{Schedule: "* * * * *", Timezone: "UTC", NextAt: &at}
	for _, c := range []struct {
		name   string
		job    state.CronJob
		now    time.Time
		run    bool
		missed int
		next   time.Time
	}{
		{"on time", every, at.Add(5 * time.Second), true, 0, at.Add(time.Minute)},
		// slipd was down for ten minutes: the newest time runs, the nine
		// before it are missed.
		{"late", every, at.Add(9*time.Minute + 30*time.Second), true, 9, at.Add(10 * time.Minute)},
		{"daily, hours late", state.CronJob{Schedule: "0 10 * * *", Timezone: "UTC", NextAt: &at}, at.Add(3 * time.Hour), false, 1,
			at.Add(24 * time.Hour)},
	} {
		plan, err := planCron(c.job, c.now)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (plan.RunAt != nil) != c.run || plan.Missed != c.missed || plan.Next == nil || !plan.Next.Equal(c.next) || !plan.Due.Equal(at) {
			t.Errorf("%s: %+v", c.name, plan)
		}
		if c.missed > 0 && !plan.MissedFrom.Equal(at) {
			t.Errorf("%s: missed from %v", c.name, plan.MissedFrom)
		}
	}
}

func TestCronFlow(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 2, 0, 0, time.UTC)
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
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}

	if _, err := cp.CreateCronJob(ctx, "shop", "", "web", CronJobRequest{Name: "x", Schedule: "nope", Command: "x"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad schedule: %v", err)
	}
	if _, err := cp.CronPreview("61 * * * *", ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad preview: %v", err)
	}
	job, err := cp.CreateCronJob(ctx, "shop", "", "web", CronJobRequest{Name: "report", Schedule: "*/5 * * * *", Command: "echo $HOME"})
	if err != nil || !job.Enabled || len(job.NextRuns) != 5 || !job.NextRuns[0].Equal(time.Date(2026, 12, 12, 10, 5, 0, 0, time.UTC)) {
		t.Fatalf("create: %+v %v", job, err)
	}
	off := false
	if v, err := cp.UpdateCronJob(ctx, "shop", "", "web", "report", CronJobPatch{Enabled: &off}); err != nil || len(v.NextRuns) != 0 {
		t.Fatalf("disable: %+v %v", v, err)
	}
	on := true
	if _, err := cp.UpdateCronJob(ctx, "shop", "", "web", "report", CronJobPatch{Enabled: &on}); err != nil {
		t.Fatal(err)
	}

	// Not due yet; then due.
	if err := cp.sweepCron(ctx); err != nil {
		t.Fatal(err)
	}
	if runs, _ := cp.ListCronRuns(ctx, "shop", "", "web", "report"); len(runs) != 0 {
		t.Fatalf("ran early: %+v", runs)
	}
	now = time.Date(2026, 12, 12, 10, 5, 3, 0, time.UTC)
	if err := cp.sweepCron(ctx); err != nil {
		t.Fatal(err)
	}
	active, _ := store.ActiveCronRuns(ctx, "n1")
	jobs := cronRunJobs(active)
	if len(jobs) != 1 || !slices.Equal(jobs[0].GetCommand(), []string{"/bin/sh", "-c", "echo $HOME"}) || jobs[0].GetWorkload() != "shop-web" ||
		jobs[0].GetTimeoutSeconds() != 3600 {
		t.Fatalf("desired runs: %+v", jobs)
	}

	svc := &agentService{cp: cp}
	node := context.WithValue(ctx, nodeIDKey{}, "n1")
	report := func(s *agentv1.CronRunStatus) {
		t.Helper()
		if _, err := svc.ReportStatus(node, &agentv1.ReportStatusRequest{CronRuns: []*agentv1.CronRunStatus{s}}); err != nil {
			t.Fatal(err)
		}
	}
	jobID := jobs[0].GetJobId()
	report(&agentv1.CronRunStatus{JobId: jobID, Number: 1, State: agentv1.CronRunState_CRON_RUN_STATE_RUNNING})
	report(&agentv1.CronRunStatus{JobId: jobID, Number: 1, State: agentv1.CronRunState_CRON_RUN_STATE_FAILED, ExitCode: 2,
		Output: "\x1b[31mno\x1b[0m\n"})
	run, err := cp.GetCronRun(ctx, "shop", "", "web", "report", 1)
	if err != nil || run.Status != state.CronFailed || run.ExitCode == nil || *run.ExitCode != 2 || run.NodeID != "n1" || run.Output != "[31mno[0m\n" {
		t.Fatalf("run: %+v %v", run, err)
	}

	if err := checkAndSend(cp); err != nil {
		t.Fatal(err)
	}
	alerts, err := cp.ListAlerts(ctx, true, nil)
	if err != nil || len(alerts) != 1 || alerts[0].Rule != RuleCronFailed || alerts[0].Subject != "shop/web cron report" {
		t.Fatalf("alerts: %+v %v", alerts, err)
	}

	// Run now, which succeeds: the alert resolves.
	manual, err := cp.RunCronJob(ctx, "shop", "", "web", "report")
	if err != nil || manual.Number != 2 {
		t.Fatalf("run now: %+v %v", manual, err)
	}
	report(&agentv1.CronRunStatus{JobId: jobID, Number: 2, State: agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED})
	if r, _ := cp.GetCronRun(ctx, "shop", "", "web", "report", 2); r.Status != state.CronSucceeded || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("run 2: %+v", r)
	}
	if err := checkAndSend(cp); err != nil {
		t.Fatal(err)
	}
	if alerts, _ := cp.ListAlerts(ctx, true, nil); len(alerts) != 0 {
		t.Fatalf("still firing: %+v", alerts)
	}

	// A run that could not start keeps its message and has no exit code.
	if _, err := cp.RunCronJob(ctx, "shop", "", "web", "report"); err != nil {
		t.Fatal(err)
	}
	report(&agentv1.CronRunStatus{JobId: jobID, Number: 3, State: agentv1.CronRunState_CRON_RUN_STATE_FAILED, Message: "no such file"})
	if r, _ := cp.GetCronRun(ctx, "shop", "", "web", "report", 3); r.ExitCode != nil || r.Message != "no such file" {
		t.Fatalf("run 3: %+v", r)
	}

	if err := cp.DeleteCronJob(ctx, "shop", "", "web", "report"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.ListCronRuns(ctx, "shop", "", "web", "report"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("runs of a deleted job: %v", err)
	}
}
