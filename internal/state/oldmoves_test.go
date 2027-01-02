package state

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestOldMoves(t *testing.T) {
	s, _ := moveSetup(t)
	add := func(node string) (OldMove, error) {
		return s.AddOldMove(ctx, OldMove{NodeID: node, Project: "shop", Environment: "production", Status: OldMoveRunning, Step: "check", Services: []string{"files"},
			Apps: []OldMoveApp{{Service: "files", Name: "shop-files", Part: "web"}}, Hosts: []string{"files.example.com"}, StartedAt: t0})
	}
	m, err := add("n1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := add("n1"); !errors.Is(err, ErrConflict) {
		t.Errorf("two at once: %v", err)
	}
	if _, err := add("n2"); err != nil {
		t.Errorf("on another server: %v", err)
	}
	if got, err := s.OldMoves(ctx, ""); err != nil || len(got) != 2 {
		t.Errorf("those that go on: %+v %v", got, err)
	}
	stopped, done := t0.Add(time.Minute), t0.Add(2*time.Minute)
	m.Status, m.Step, m.Jobs, m.Notes, m.Message, m.StoppedAt, m.FinishedAt = OldMoveFailed, "copy", []string{"files/nightly"}, []string{"a note"}, "no room", &stopped, &done
	if err := s.SaveOldMove(ctx, m); err != nil {
		t.Fatal(err)
	}
	got, err := s.OldMoves(ctx, "n1")
	if err != nil || len(got) != 1 || !got[0].StoppedAt.Equal(stopped) || !got[0].FinishedAt.Equal(done) {
		t.Fatalf("%+v %v", got, err)
	}
	got[0].StartedAt, got[0].StoppedAt, got[0].FinishedAt = m.StartedAt, m.StoppedAt, m.FinishedAt
	if !reflect.DeepEqual(got[0], m) {
		t.Errorf("%+v\n%+v", got[0], m)
	}
	// The next one may begin, and then this one cannot go on again.
	if _, err := add("n1"); err != nil {
		t.Error(err)
	}
	m.Status, m.FinishedAt = OldMoveUndoing, nil
	if err := s.SaveOldMove(ctx, m); !errors.Is(err, ErrConflict) {
		t.Errorf("two at once: %v", err)
	}
}
