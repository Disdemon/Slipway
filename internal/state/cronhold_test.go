package state

import (
	"strings"
	"testing"
	"time"
)

// TestCronHoldRecord: a held run is not stale however long ago it was due,
// a run replacing it waits no longer than it would have, and one let go has
// its time to start counted from then.
func TestCronHoldRecord(t *testing.T) {
	s := cronSetup(t)
	j := addCron(t, s, CronJob{Name: "tick", Schedule: "* * * * *", Command: "x", Overlap: OverlapReplace, Enabled: true})
	due(t, s, j, t0.Add(time.Minute))
	held := t0.Add(time.Minute)
	if changed, err := s.HoldCronRun(ctx, j.ID, 1, 1, held); err != nil || !changed {
		t.Fatalf("hold: %v %v", changed, err)
	}
	if changed, err := s.HoldCronRun(ctx, j.ID, 1, 1, held.Add(time.Minute)); err != nil || changed {
		t.Fatalf("hold again: %v %v", changed, err)
	}

	due(t, s, j, t0.Add(2*time.Minute))
	runs, err := s.ListCronRuns(ctx, "shop", "", "web", "tick")
	if err != nil {
		t.Fatal(err)
	}
	if r := runs[0]; r.Number != 2 || r.HeldAt == nil || !r.HeldAt.Equal(held) || r.HeldDeploy != 1 {
		t.Fatalf("replacing run: %+v", r)
	}

	if r := runs[1]; r.Status != CronCancelled || r.ReleasedAt == nil || r.Hold != "was waiting for the pre-deploy command of deploy #1" {
		t.Fatalf("replaced run: %+v", r)
	}

	// Held, it is not missed, and no other hold resets its clock.
	later := t0.Add(time.Hour)
	if stale, _, err := s.FailStaleCronRuns(ctx, later); err != nil || len(stale) != 0 {
		t.Fatalf("stale: %+v %v", stale, err)
	}
	if _, err := s.HoldCronRun(ctx, j.ID, 2, 2, later); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.GetCronRun(ctx, "shop", "", "web", "tick", 2); !r.HeldAt.Equal(held) || r.HeldDeploy != 2 {
		t.Fatalf("held for a newer deploy: %+v", r)
	}

	if ok, err := s.ReleaseCronRun(ctx, j.ID, 2, true, later); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if ok, err := s.ReleaseCronRun(ctx, j.ID, 2, true, later); err != nil || ok {
		t.Fatalf("release again: %v %v", ok, err)
	}
	// It waited as long as it may: no newer command holds it.
	if changed, err := s.HoldCronRun(ctx, j.ID, 2, 3, later); err != nil || changed {
		t.Fatalf("held after giving up: %v %v", changed, err)
	}
	r, err := s.GetCronRun(ctx, "shop", "", "web", "tick", 2)
	if err != nil || !r.HoldExpired || !strings.Contains(r.Hold, "waited 59m0s") {
		t.Fatalf("released: %+v %v", r, err)
	}
	if stale, _, err := s.FailStaleCronRuns(ctx, later.Add(CronStartDeadline-time.Second)); err != nil || len(stale) != 0 {
		t.Fatalf("stale too soon: %+v %v", stale, err)
	}
	if stale, _, err := s.FailStaleCronRuns(ctx, later.Add(CronStartDeadline+time.Second)); err != nil || len(stale) != 1 {
		t.Fatalf("not stale: %+v %v", stale, err)
	}
}
