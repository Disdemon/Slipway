package state

import (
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
	if _, err := s.SetCIGate(ctx, "default", "", "web", true, time.Hour, t0); err != nil {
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
		if _, err := s.SetCIGate(ctx, "default", "", "web", true, bad, t0); err == nil {
			t.Errorf("accepted a limit of %s", bad)
		}
	}
	if _, err := s.SetCIGate(ctx, "default", "", "db", true, 0, t0); err == nil {
		t.Error("accepted a service that runs an image")
	}
	got, err := s.SetCIGate(ctx, "default", "", "web", true, 0, t0)
	if err != nil || !got.Git.Waits() || got.Git.CITimeout() != DefaultCITimeout {
		t.Fatalf("on: %+v %v", got.Git, err)
	}
	// A deploy that says nothing about the gate keeps it.
	kept := GitSource{Repository: got.Git.Repository}.KeepCIGate(got.Git)
	if !kept.Waits() {
		t.Fatal("not kept")
	}
	got, err = s.SetCIGate(ctx, "default", "", "web", false, 0, t0)
	if err != nil || got.Git.Waits() || got.Git.WaitForCI != nil {
		t.Fatalf("off: %+v %v", got.Git, err)
	}
}
