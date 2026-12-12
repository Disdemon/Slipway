package state

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestControlPlaneBackup(t *testing.T) {
	s := openStore(t)
	if _, err := s.ControlPlaneBackup(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("off at first: %v", err)
	}
	pub := bytes.Repeat([]byte{7}, 32)
	if err := s.SetRecoveryKey(ctx, pub[:5], "short", "me", t0); err == nil {
		t.Error("took a public key that is not 32 bytes")
	}
	if err := s.SetRecoveryKey(ctx, pub, "id1", "owner (session)", t0); err != nil {
		t.Fatal(err)
	}
	b, err := s.ControlPlaneBackup(ctx)
	if err != nil || !bytes.Equal(b.RecoveryPublic, pub) || b.KeyID != "id1" || b.LastRun != nil || b.LastSuccessAt != nil {
		t.Fatalf("%+v %v", b, err)
	}

	ok := ControlPlaneBackupRun{Trigger: "nightly", StartedAt: t0, FinishedAt: t0.Add(time.Minute), OK: true, Name: "a.swbk", Size: 42}
	if err := s.RecordControlPlaneBackup(ctx, ok); err != nil {
		t.Fatal(err)
	}
	failed := ControlPlaneBackupRun{Trigger: "manual", StartedAt: t0.Add(time.Hour), FinishedAt: t0.Add(2 * time.Hour), Error: "no bucket"}
	if err := s.RecordControlPlaneBackup(ctx, failed); err != nil {
		t.Fatal(err)
	}
	b, _ = s.ControlPlaneBackup(ctx)
	if b.LastRun == nil || b.LastRun.Error != "no bucket" || b.LastRun.OK || !b.LastRun.FinishedAt.Equal(failed.FinishedAt) {
		t.Errorf("last run %+v", b.LastRun)
	}
	if b.LastSuccessAt == nil || !b.LastSuccessAt.Equal(ok.FinishedAt) {
		t.Errorf("last success %v", b.LastSuccessAt)
	}

	// A new key keeps the record.
	if err := s.SetRecoveryKey(ctx, bytes.Repeat([]byte{8}, 32), "id2", "me", t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if b, _ = s.ControlPlaneBackup(ctx); b.KeyID != "id2" || b.LastSuccessAt == nil {
		t.Errorf("after a new key: %+v", b)
	}
	if err := s.DeleteControlPlaneBackup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlPlaneBackup(ctx); !errors.Is(err, ErrNotFound) {
		t.Errorf("after turning off: %v", err)
	}
}
