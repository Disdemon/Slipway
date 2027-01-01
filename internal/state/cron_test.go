package state

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

// cronSetup makes project shop with web placed on n1.
func cronSetup(t *testing.T) *PostgresStore {
	t.Helper()
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx"}, "")
	return s
}

func addCron(t *testing.T, s *PostgresStore, j CronJob) CronJob {
	t.Helper()
	j, err := s.CreateCronJob(ctx, "shop", "", "web", j, t0)
	if err != nil {
		t.Fatalf("create cron %s: %v", j.Name, err)
	}
	return j
}

// due runs the job's schedule as the scheduler would, for a run at its
// next time.
func due(t *testing.T, s *PostgresStore, j CronJob, now time.Time) CronScheduled {
	t.Helper()
	cur, err := s.GetCronJob(ctx, "shop", "", "web", j.Name)
	if err != nil {
		t.Fatal(err)
	}
	at := *cur.NextAt
	next := at.Add(time.Minute)
	out, err := s.ScheduleCronJob(ctx, cur.ID, CronPlan{Due: at, RunAt: &at, Next: &next}, now)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCronJobCreateAndUpdate(t *testing.T) {
	s := cronSetup(t)
	db, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres"}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []CronJob{
		{Name: "Bad Name", Schedule: "* * * * *", Command: "x"},
		{Name: "ok", Schedule: "nope", Command: "x"},
		{Name: "ok", Schedule: "* * * * *"},
		{Name: "ok", Schedule: "* * * * *", Command: "x", Overlap: "sometimes"},
		{Name: "ok", Schedule: "* * * * *", Command: "x", TimeoutSeconds: 5},
		{Name: "ok", Schedule: "* * * * *", Command: "x", Retries: 6},
	} {
		if _, err := s.CreateCronJob(ctx, "shop", "", "web", bad, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want ErrInvalid", bad, err)
		}
	}
	if _, err := s.CreateCronJob(ctx, "shop", "", db.Name, CronJob{Name: "x", Schedule: "@daily", Command: "x"}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("cron on a database: %v", err)
	}

	j := addCron(t, s, CronJob{Name: "report", Schedule: "0  3 * * *", Timezone: "Europe/Berlin", Command: " ./report ", Enabled: true})
	if j.Schedule != "0 3 * * *" || j.Command != "./report" || j.Overlap != OverlapSkip || j.TimeoutSeconds != DefaultCronTimeout {
		t.Fatalf("defaults: %+v", j)
	}
	// 12:00 UTC on 9 December; 03:00 Berlin is 02:00 UTC the next day.
	if want := time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC); j.NextAt == nil || !j.NextAt.Equal(want) {
		t.Fatalf("next at %v, want %v", j.NextAt, want)
	}
	if _, err := s.CreateCronJob(ctx, "shop", "", "web", CronJob{Name: "report", Schedule: "@daily", Command: "x"}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}

	off, err := s.UpdateCronJob(ctx, "shop", "", "web", "report", func(j CronJob) CronJob { j.Enabled = false; return j }, t0)
	if err != nil || off.NextAt != nil {
		t.Fatalf("disable: %+v %v", off, err)
	}
	later := t0.Add(48 * time.Hour)
	on, err := s.UpdateCronJob(ctx, "shop", "", "web", "report", func(j CronJob) CronJob {
		j.Enabled, j.Schedule, j.Timezone = true, "30 * * * *", ""
		return j
	}, later)
	if err != nil || on.Timezone != "UTC" || on.NextAt == nil || !on.NextAt.Equal(later.Add(30*time.Minute)) {
		t.Fatalf("enable: %+v %v", on, err)
	}
	if _, err := s.UpdateCronJob(ctx, "shop", "", "web", "report", func(j CronJob) CronJob { j.Retries = 9; return j }, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad update: %v", err)
	}
	jobs, err := s.ListCronJobs(ctx, "shop", "", "web")
	if err != nil || len(jobs) != 1 || jobs[0].LastRun != nil {
		t.Fatalf("list: %+v %v", jobs, err)
	}
}

func TestCronRunsAndRetries(t *testing.T) {
	s := cronSetup(t)
	j := addCron(t, s, CronJob{Name: "sync", Schedule: "* * * * *", Command: "./sync", Retries: 1, Enabled: true})
	gen := generation(t, s, "n1")
	out := due(t, s, j, t0.Add(time.Minute))
	if len(out.Runs) != 1 || out.Runs[0].Status != CronQueued || out.Runs[0].Number != 1 || generation(t, s, "n1") != gen+1 {
		t.Fatalf("scheduled: %+v", out)
	}
	active, err := s.ActiveCronRuns(ctx, "n1")
	if err != nil || len(active) != 1 || active[0].Workload != "shop-web" || active[0].Command != "./sync" || active[0].Job != "sync" {
		t.Fatalf("active: %+v %v", active, err)
	}
	if a, _ := s.ActiveCronRuns(ctx, "n2"); len(a) != 0 {
		t.Fatalf("another node's: %+v", a)
	}

	// Skipped while it is going; recorded, not run.
	out = due(t, s, j, t0.Add(2*time.Minute))
	if len(out.Runs) != 1 || out.Runs[0].Status != CronSkipped || !strings.Contains(out.Runs[0].Message, "#1") {
		t.Fatalf("skip: %+v", out.Runs)
	}
	if _, _, err := s.RunCronJob(ctx, "shop", "", "web", "sync", t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("run now while going: %v", err)
	}

	started := t0.Add(61 * time.Second)
	if _, err := s.UpdateCronRun(ctx, "n2", j.ID, 1, CronRunUpdate{Status: CronRunning}, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another node: %v", err)
	}
	o, err := s.UpdateCronRun(ctx, "n1", j.ID, 1, CronRunUpdate{Status: CronRunning, StartedAt: &started}, t0.Add(2*time.Minute))
	if err != nil || o.Settled || o.Run.StartedAt == nil || !o.Run.StartedAt.Equal(started) || o.Run.NodeID != "n1" {
		t.Fatalf("running: %+v %v", o, err)
	}
	code := 3
	o, err = s.UpdateCronRun(ctx, "n1", j.ID, 1, CronRunUpdate{Status: CronFailed, ExitCode: &code, Output: "oops\n"}, t0.Add(3*time.Minute))
	if err != nil || !o.Settled || o.Retry == nil || o.Retry.Attempt != 2 || o.Retry.Trigger != CronRetry {
		t.Fatalf("failed: %+v %v", o, err)
	}
	if want := t0.Add(3*time.Minute + 30*time.Second); !o.Retry.NotBefore.Equal(want) {
		t.Fatalf("retry waits until %v, want %v", o.Retry.NotBefore, want)
	}
	// No alert while the retry waits.
	if alerts, err := s.CronAlerts(ctx); err != nil || len(alerts) != 0 {
		t.Fatalf("alerts during retry: %+v %v", alerts, err)
	}
	if _, err := s.UpdateCronRun(ctx, "n1", j.ID, 1, CronRunUpdate{Status: CronSucceeded}, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a finished run changed again: %v", err)
	}
	run, err := s.GetCronRun(ctx, "shop", "", "web", "sync", 1)
	if err != nil || run.Output != "oops\n" || run.ExitCode == nil || *run.ExitCode != 3 {
		t.Fatalf("run 1: %+v %v", run, err)
	}

	// The retry times out too: no more tries, and it alerts.
	n := o.Retry.Number
	if _, err := s.UpdateCronRun(ctx, "n1", j.ID, n, CronRunUpdate{Status: CronTimedOut, Message: "stopped after 1h"}, t0.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	alerts, err := s.CronAlerts(ctx)
	if err != nil || len(alerts) != 1 || alerts[0].Run.Status != CronTimedOut || alerts[0].Job.Name != "sync" {
		t.Fatalf("alerts: %+v %v", alerts, err)
	}
	if a, _ := s.ActiveCronRuns(ctx, "n1"); len(a) != 0 {
		t.Fatalf("still active: %+v", a)
	}

	// A run by hand that succeeds ends the alert.
	man, _, err := s.RunCronJob(ctx, "shop", "", "web", "sync", t0.Add(6*time.Minute))
	if err != nil || man.Trigger != CronManual {
		t.Fatalf("run now: %+v %v", man, err)
	}
	if _, err := s.UpdateCronRun(ctx, "n1", j.ID, man.Number, CronRunUpdate{Status: CronSucceeded, ExitCode: new(int)}, t0.Add(7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if alerts, _ := s.CronAlerts(ctx); len(alerts) != 0 {
		t.Fatalf("alerts after success: %+v", alerts)
	}
	runs, err := s.ListCronRuns(ctx, "shop", "", "web", "sync")
	if err != nil || len(runs) != 4 || runs[0].Number != man.Number || runs[0].Output != "" {
		t.Fatalf("runs: %+v %v", runs, err)
	}
}

func TestCronOverlapQueueAndReplace(t *testing.T) {
	s := cronSetup(t)
	q := addCron(t, s, CronJob{Name: "queue", Schedule: "* * * * *", Command: "x", Overlap: OverlapQueue, Enabled: true})
	due(t, s, q, t0.Add(time.Minute))
	out := due(t, s, q, t0.Add(2*time.Minute))
	if out.Runs[0].Status != CronQueued {
		t.Fatalf("queued: %+v", out.Runs)
	}
	active, _ := s.ActiveCronRuns(ctx, "n1")
	if len(active) != 1 || active[0].Number != 1 {
		t.Fatalf("only the first goes: %+v", active)
	}
	if _, err := s.UpdateCronRun(ctx, "n1", q.ID, 1, CronRunUpdate{Status: CronSucceeded, ExitCode: new(int)}, t0.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	active, _ = s.ActiveCronRuns(ctx, "n1")
	if len(active) != 1 || active[0].Number != 2 || !active[0].NotBefore.Equal(t0.Add(20*time.Minute)) {
		t.Fatalf("then the second, from now: %+v", active)
	}

	r := addCron(t, s, CronJob{Name: "replace", Schedule: "* * * * *", Command: "x", Overlap: OverlapReplace, Enabled: true})
	due(t, s, r, t0.Add(time.Minute))
	if _, err := s.UpdateCronRun(ctx, "n1", r.ID, 1, CronRunUpdate{Status: CronRunning}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	gen := generation(t, s, "n1")
	due(t, s, r, t0.Add(2*time.Minute))
	first, err := s.GetCronRun(ctx, "shop", "", "web", "replace", 1)
	if err != nil || first.Status != CronCancelled || !strings.Contains(first.Message, "replaced by run #2") || generation(t, s, "n1") <= gen {
		t.Fatalf("replaced: %+v %v", first, err)
	}

	// Deleting a job with a run going tells its node.
	gen = generation(t, s, "n1")
	change, err := s.DeleteCronJob(ctx, "shop", "", "web", "replace")
	if err != nil || len(change.Nodes) != 1 || generation(t, s, "n1") != gen+1 {
		t.Fatalf("delete: %+v %v", change, err)
	}
	if _, err := s.GetCronJob(ctx, "shop", "", "web", "replace"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("gone: %v", err)
	}
}

func TestCronMissedStaleAndPrune(t *testing.T) {
	s := cronSetup(t)
	j := addCron(t, s, CronJob{Name: "tick", Schedule: "* * * * *", Command: "x", TimeoutSeconds: 60, Enabled: true})
	at := *j.NextAt
	last, next := at.Add(9*time.Minute), at.Add(10*time.Minute)
	out, err := s.ScheduleCronJob(ctx, j.ID, CronPlan{Due: at, Missed: 9, MissedFrom: at, MissedTo: last.Add(-time.Minute), RunAt: &last, Next: &next}, last)
	if err != nil || len(out.Runs) != 2 || out.Runs[0].Status != CronMissed || !strings.Contains(out.Runs[0].Message, "9 scheduled runs") ||
		out.Runs[1].Status != CronQueued {
		t.Fatalf("missed: %+v %v", out.Runs, err)
	}
	// A plan for a time already handled does nothing.
	if out, err := s.ScheduleCronJob(ctx, j.ID, CronPlan{Due: at, RunAt: &at, Next: &next}, last); err != nil || len(out.Runs) != 0 {
		t.Fatalf("stale plan: %+v %v", out, err)
	}

	// Not started 10 minutes on: missed.
	alerts, _, err := s.FailStaleCronRuns(ctx, last.Add(5*time.Minute))
	if err != nil || len(alerts) != 0 {
		t.Fatalf("too soon: %+v %v", alerts, err)
	}
	alerts, change, err := s.FailStaleCronRuns(ctx, last.Add(11*time.Minute))
	if err != nil || len(alerts) != 1 || alerts[0].Run.Status != CronMissed || len(change.Nodes) != 1 {
		t.Fatalf("not started: %+v %v", alerts, err)
	}

	// Running past its timeout with no word: failed.
	man, _, err := s.RunCronJob(ctx, "shop", "", "web", "tick", last.Add(12*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	start := last.Add(12 * time.Minute)
	if _, err := s.UpdateCronRun(ctx, "n1", j.ID, man.Number, CronRunUpdate{Status: CronRunning, StartedAt: &start}, start); err != nil {
		t.Fatal(err)
	}
	if alerts, _, _ := s.FailStaleCronRuns(ctx, start.Add(5*time.Minute)); len(alerts) != 0 {
		t.Fatalf("within grace: %+v", alerts)
	}
	alerts, _, err = s.FailStaleCronRuns(ctx, start.Add(12*time.Minute))
	if err != nil || len(alerts) != 1 || alerts[0].Run.Status != CronFailed || !strings.Contains(alerts[0].Run.Message, "stopped reporting") {
		t.Fatalf("stale running: %+v %v", alerts, err)
	}

	// Old runs go, but the newest stays.
	n, err := s.PruneCronRuns(ctx, start.Add(time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("pruned %d: %v", n, err)
	}
	runs, _ := s.ListCronRuns(ctx, "shop", "", "web", "tick")
	if len(runs) != 1 || runs[0].Number != man.Number {
		t.Fatalf("kept: %+v", runs)
	}
}

func TestCronUnplacedServiceFails(t *testing.T) {
	s := openStore(t)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx"}, "")
	j := addCron(t, s, CronJob{Name: "x", Schedule: "* * * * *", Command: "x", Enabled: true})
	out := due(t, s, j, t0.Add(time.Minute))
	if len(out.Runs) != 1 || out.Runs[0].Status != CronFailed || !strings.Contains(out.Runs[0].Message, "not running on a server") {
		t.Fatalf("unplaced: %+v", out.Runs)
	}
	if _, _, err := s.RunCronJob(ctx, "shop", "", "web", "x", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("run now unplaced: %v", err)
	}
}

func TestTrimOutput(t *testing.T) {
	long := strings.Repeat("line of output\n", 30000)
	got := TrimOutput(long)
	if len(got) > MaxCronOutput+64 || !strings.HasPrefix(got, "[earlier output cut]\nline of output\n") || !strings.HasSuffix(got, "line of output\n") {
		t.Fatalf("trimmed to %d bytes: %q…", len(got), got[:60])
	}
	if TrimOutput("a\x00b\xff") != "ab�" {
		t.Fatalf("cleaned: %q", TrimOutput("a\x00b\xff"))
	}
}

// A server whose clock is behind says a run started before it was due. Were
// that believed, the run would be given up as one that takes too long.
func TestCronRunFromAServerWithASlowClock(t *testing.T) {
	s := cronSetup(t)
	j := addCron(t, s, CronJob{Name: "tick", Schedule: "* * * * *", Command: "x", TimeoutSeconds: 60, Enabled: true})
	at := *j.NextAt
	due(t, s, j, at)
	said := at.Add(-time.Hour)
	o, err := s.UpdateCronRun(ctx, "n1", j.ID, 1, CronRunUpdate{Status: CronRunning, StartedAt: &said}, at.Add(time.Second))
	if err != nil || o.Run.StartedAt == nil || !o.Run.StartedAt.Equal(at) {
		t.Fatalf("started at %v, %v, want %s", o.Run.StartedAt, err, at)
	}
	if alerts, _, err := s.FailStaleCronRuns(ctx, at.Add(time.Minute)); err != nil || len(alerts) != 0 {
		t.Fatalf("given up: %+v %v", alerts, err)
	}
}
