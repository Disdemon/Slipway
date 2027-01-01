package state

import (
	"errors"
	"testing"
	"time"
)

// A plan may be undone days after it was approved. It counts as cut off once
// the undo itself has taken too long, not at the next sweep.
func TestUndoOfAnOldPlanIsNotStale(t *testing.T) {
	s := openStore(t)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	p, err := s.CreatePlan(ctx, Plan{Project: "shop", Environment: "production", Service: "web", Status: PlanProposed, Steps: []PlanStep{}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	stale := 30 * time.Minute
	sweep := func(now time.Time, want PlanStatus) {
		t.Helper()
		if err := s.ExpirePlans(ctx, now.Add(-24*time.Hour), now.Add(-stale), now); err != nil {
			t.Fatal(err)
		}
		if p, err := s.GetPlan(ctx, p.ID); err != nil || p.Status != want {
			t.Fatalf("at %s it is %s (%q), %v; want %s", now.Sub(t0), p.Status, p.Message, err, want)
		}
	}
	// It waited longer than a run may take.
	approved := t0.Add(stale + time.Hour)
	if _, err := s.MovePlan(ctx, p.ID, []PlanStatus{PlanProposed}, PlanRunning, "ann", false, approved); err != nil {
		t.Fatal(err)
	}
	sweep(approved.Add(time.Minute), PlanRunning)
	if err := s.FinishPlan(ctx, p.ID, PlanSucceeded, nil, "", "", approved.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}

	undo := func(now time.Time) error {
		_, err := s.MovePlan(ctx, p.ID, []PlanStatus{PlanSucceeded, PlanFailed}, PlanUndoing, "ann", false, now)
		return err
	}
	undone := approved.Add(48 * time.Hour)
	if err := undo(undone); err != nil {
		t.Fatal(err)
	}
	sweep(undone.Add(time.Minute), PlanUndoing)
	if err := undo(undone.Add(time.Minute)); !errors.Is(err, ErrConflict) {
		t.Errorf("undone twice at once: %v", err)
	}
	if p, err := s.GetPlan(ctx, p.ID); err != nil || p.DecidedAt == nil || !p.DecidedAt.Equal(approved) {
		t.Errorf("approved at %v, %v; want %v", p.DecidedAt, err, approved)
	}
	// slipd was stopped in the middle of it.
	sweep(undone.Add(stale+time.Minute), PlanFailed)
}
