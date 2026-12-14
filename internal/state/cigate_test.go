package state

import (
	"strings"
	"testing"
	"time"
)

// A variable change builds what is running and leaves the commit that waits
// for CI waiting, as the newest build.
func TestVariableChangesKeepACommitWaiting(t *testing.T) {
	s := openStore(t)
	svc := deployedWithDB(t, s)
	if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{"API_URL": ScopeBuild}}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 2)
	if _, err := s.SetCIGate(ctx, "default", "", "web", true, time.Hour, 0, t0); err != nil {
		t.Fatal(err)
	}
	waiting := push(t, s, svc.ID, sha2)
	status := func(number int, want BuildStatus, commit string) {
		t.Helper()
		b, err := s.GetBuild(ctx, "default", "", "web", number)
		if err != nil || b.Status != want || b.Commit != commit {
			t.Fatalf("build %d = %s of %s, want %s of %s: %v", number, b.Status, b.Commit, want, commit, err)
		}
	}
	status(waiting, BuildWaiting, sha2)

	change := setAPI(t, s, "https://two")
	if len(change.Rebuilt) != 1 || change.Rebuilt[0].Build.Commit != sha1 {
		t.Fatalf("built %+v, want the running %s", change.Rebuilt, sha1)
	}
	status(waiting, BuildCanceled, sha2)
	status(waiting+1, BuildQueued, sha1)
	status(waiting+2, BuildWaiting, sha2)

	// The rebuild deploys although a newer build waits.
	finishBuild(t, s, waiting+1)
	released, _, ok, err := s.ReleaseBuild(ctx, svc.ID, waiting+2, t0)
	if err != nil || !ok || released.Status != BuildQueued {
		t.Fatalf("release: %+v %v %v", released, ok, err)
	}
	finishBuild(t, s, waiting+2)
}

func TestCIGateSetting(t *testing.T) {
	s := openStore(t)
	svc := deployedWithDB(t, s)
	if svc.Git.Waits() {
		t.Fatal("on by default")
	}
	for _, bad := range []time.Duration{time.Second, 25 * time.Hour} {
		if _, err := s.SetCIGate(ctx, "default", "", "web", true, bad, 0, t0); err == nil {
			t.Errorf("accepted a limit of %s", bad)
		}
	}
	if _, err := s.SetCIGate(ctx, "default", "", "db", true, 0, 0, t0); err == nil {
		t.Error("accepted a service that runs an image")
	}
	got, err := s.SetCIGate(ctx, "default", "", "web", true, 0, 0, t0)
	if err != nil || !got.Git.Waits() || got.Git.CITimeout() != DefaultCITimeout {
		t.Fatalf("on: %+v %v", got.Git, err)
	}
	// A deploy that says nothing about the gate keeps it.
	kept := GitSource{Repository: got.Git.Repository}.KeepCIGate(got.Git)
	if !kept.Waits() {
		t.Fatal("not kept")
	}
	got, err = s.SetCIGate(ctx, "default", "", "web", false, 0, 0, t0)
	if err != nil || got.Git.Waits() || got.Git.WaitForCI != nil {
		t.Fatalf("off: %+v %v", got.Git, err)
	}
}

// With a commit waiting, a variable change builds the one that passed and is
// still on its way, not the older one the service runs.
func TestVariableChangesKeepAPassedBuild(t *testing.T) {
	s := openStore(t)
	svc := deployedWithDB(t, s)
	if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{"API_URL": ScopeBuild}}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 2)
	if _, err := s.SetCIGate(ctx, "default", "", "web", true, 0, 0, t0); err != nil {
		t.Fatal(err)
	}
	passed := push(t, s, svc.ID, sha2)
	if _, _, ok, err := s.ReleaseBuild(ctx, svc.ID, passed, t0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	push(t, s, svc.ID, sha3) // waits behind it

	change := setAPI(t, s, "https://two")
	if len(change.Rebuilt) != 1 || change.Rebuilt[0].Build.Commit != sha2 {
		t.Fatalf("built %+v, want %s, which passed CI", change.Rebuilt, sha2)
	}
}

// A rollback cancels the commit that waits, or it would undo the rollback
// when it passed.
func TestRollbackCancelsAWaitingCommit(t *testing.T) {
	s := openStore(t)
	svc := deployedWithDB(t, s)
	if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{"API_URL": ScopeBuild}}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 2)
	if _, err := s.SetCIGate(ctx, "default", "", "web", true, 0, 0, t0); err != nil {
		t.Fatal(err)
	}
	waiting := push(t, s, svc.ID, sha2)
	got, _, err := s.Rollback(ctx, "default", "", "web", 1, t0)
	if err != nil || got.Build.Status != BuildCanceled {
		t.Fatalf("%+v %v", got.Build, err)
	}
	b, err := s.GetBuild(ctx, "default", "", "web", waiting)
	if err != nil || b.Status != BuildCanceled || !strings.Contains(b.Message, "rolled back to deploy #1") {
		t.Fatalf("%+v %v", b, err)
	}
	if _, _, ok, err := s.ReleaseBuild(ctx, svc.ID, waiting, t0); err != nil || ok {
		t.Fatal("released after the rollback", err)
	}
	// Nor does a later variable change build it.
	change := setAPI(t, s, "https://after")
	for _, r := range change.Rebuilt {
		if r.Build.Commit == sha2 {
			t.Fatalf("built the commit that never passed: %+v", r.Build)
		}
	}
}
