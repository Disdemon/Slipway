package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func deployNumbers(t *testing.T, s *PostgresStore, name string) []string {
	t.Helper()
	ds, err := s.ListDeploys(ctx, "default", "", name, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range ds {
		label := string(d.Status)
		if d.RollbackOf != 0 {
			label += " rollback"
			if d.Automatic {
				label += " auto"
			}
		}
		out = append(out, d.Spec.Image+" "+label)
	}
	return out
}

func finish(t *testing.T, s *PostgresStore, svc Service, number int, status DeployStatus, msg string) DeployOutcome {
	t.Helper()
	out, err := s.FinishDeploy(ctx, svc.ID, number, status, msg, t0)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDeploysAndAutomaticRollback(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	spec := func(image string) workload.Spec { return workload.Spec{Name: "web", Image: image} }

	svc, _ := put(t, s, "default", spec("app:1"), "")
	if svc.Deploy.Number != 1 || svc.Deploy.Status != DeployPending {
		t.Fatalf("first deploy = %+v", svc.Deploy)
	}
	pending, err := s.PendingDeploys(ctx, "n1")
	if err != nil || len(pending) != 1 || pending[0].Deploy.Number != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if out := finish(t, s, svc, 1, DeploySucceeded, ""); !out.Settled {
		t.Fatal("not settled")
	}
	if pending, _ := s.PendingDeploys(ctx, "n1"); len(pending) != 0 {
		t.Fatalf("still pending: %+v", pending)
	}

	// The same spec is not a deploy.
	if svc, _ = put(t, s, "default", spec("app:1"), ""); svc.Deploy.Number != 1 {
		t.Fatalf("unchanged spec made deploy %d", svc.Deploy.Number)
	}

	// A newer deploy supersedes one still pending.
	withDomain := ServiceOptions{Domains: []Domain{{Host: "app.example.com"}}}
	if _, _, err := s.PutService(ctx, "default", "", spec("app:2"), withDomain, t0); err != nil {
		t.Fatal(err)
	}
	svc, _, err = s.PutService(ctx, "default", "", spec("app:3"), withDomain, t0)
	if err != nil || svc.Deploy.Number != 3 {
		t.Fatalf("deploy = %+v", svc.Deploy)
	}

	// A failure rolls back to the newest deploy that succeeded, keeping the
	// domains, and tells the node.
	gen := generation(t, s, "n1")
	out := finish(t, s, svc, 3, DeployFailed, "health check did not pass")
	if !out.Settled || out.RolledBackTo != 1 || out.Service.Spec.Image != "app:1" || !slices.Equal(out.Change.Nodes, []string{"n1"}) {
		t.Fatalf("outcome = %+v", out)
	}
	if d := out.Service.Deploy; d.Number != 4 || !d.Automatic || d.RollbackOf != 1 || d.Message != "deploy #3 failed" {
		t.Fatalf("rollback deploy = %+v", d)
	}
	if len(out.Service.Domains) != 1 || generation(t, s, "n1") != gen+1 {
		t.Fatalf("domains %+v, generation %d", out.Service.Domains, generation(t, s, "n1"))
	}
	want := []string{"app:1 pending rollback auto", "app:3 failed", "app:2 superseded", "app:1 succeeded"}
	if got := deployNumbers(t, s, "web"); !slices.Equal(got, want) {
		t.Fatalf("history = %q\nwant %q", got, want)
	}
	ds, _ := s.ListDeploys(ctx, "default", "", "web", 10)
	if ds[1].Message != "health check did not pass" || ds[1].FinishedAt == nil {
		t.Fatalf("failed deploy = %+v", ds[1])
	}

	// Settling twice does nothing.
	if out := finish(t, s, svc, 3, DeployFailed, "again"); out.Settled {
		t.Fatal("settled twice")
	}
	finish(t, s, svc, 4, DeploySucceeded, "")

	// A failure that is no longer the latest deploy does not roll back.
	put(t, s, "default", spec("app:5"), "")
	put(t, s, "default", spec("app:6"), "")
	if out := finish(t, s, svc, 5, DeployFailed, "x"); out.Settled {
		t.Fatal("a superseded deploy was settled")
	}
}

// Whether the old version stops first is the service's: turning it on is no
// deploy, and going back to a version from before it keeps it.
// A restart changes the spec, for only another one gets new containers. Nothing
// else does by it: the same settings again make no deploy, and a restart that
// fails goes back to the containers from before it.
func TestRedeployRestarts(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	same := workload.Spec{Name: "web", Image: "app:1"}
	svc, _ := put(t, s, "default", same, "")
	first := svc.Spec.Hash()
	finish(t, s, svc, 1, DeploySucceeded, "")
	again := func(want int) Service {
		t.Helper()
		svc, _, err := s.Redeploy(ctx, "default", "", "web", t0)
		if err != nil || svc.Deploy.Number != want || svc.Spec.Restarted != want {
			t.Fatalf("restart: deploy %d, restarted %d, %v; want %d", svc.Deploy.Number, svc.Spec.Restarted, err, want)
		}
		return svc
	}
	svc = again(2)
	restarted := svc.Spec.Hash()
	if restarted == first {
		t.Fatal("a restart leaves the spec as it is, so no container changes")
	}
	finish(t, s, svc, 2, DeploySucceeded, "")

	// Whoever sends the settings knows nothing of restarts.
	if svc, _ = put(t, s, "default", same, ""); svc.Deploy.Number != 2 || svc.Spec.Hash() != restarted {
		t.Fatalf("the same settings made deploy %d", svc.Deploy.Number)
	}
	svc, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Env: map[string]string{"A": "1"}}, t0)
	if err != nil || svc.Deploy.Number != 3 || svc.Spec.Restarted != 2 {
		t.Fatalf("a change after a restart: %+v, restarted %d, %v", svc.Deploy, svc.Spec.Restarted, err)
	}
	before := svc.Spec.Hash()
	finish(t, s, svc, 3, DeploySucceeded, "")
	if out := finish(t, s, again(4), 4, DeployFailed, "it crashed"); out.RolledBackTo != 3 || out.Service.Spec.Hash() != before {
		t.Fatalf("rolled back to %d, restarted %d", out.RolledBackTo, out.Service.Spec.Restarted)
	}

	// What runs once runs again with every deploy.
	once, _ := put(t, s, "default", workload.Spec{Name: "setup", Image: "app:1", Once: &workload.Once{}}, "")
	finish(t, s, once, 1, DeploySucceeded, "")
	if svc, _, err := s.Redeploy(ctx, "default", "", "setup", t0); err != nil || svc.Deploy.Number != 2 || svc.Spec.Restarted != 0 {
		t.Fatalf("one that runs once: %+v, restarted %d, %v", svc.Deploy, svc.Spec.Restarted, err)
	}
}

func TestStopFirstOutlivesRollback(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	enroll(t, s, "n2", t0)
	svc, _, err := s.PutService(ctx, "default", "", workload.Spec{Name: "bot", Image: "bot:1"}, ServiceOptions{PinnedNode: "n1"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, svc, 1, DeploySucceeded, "")
	on := true
	svc, change, err := s.ChangeSettings(ctx, "default", "", "bot", SettingsChange{StopFirst: &on}, t0)
	if err != nil || !svc.Spec.StopFirst || svc.Deploy.Number != 1 || !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("turned on: %+v, %v, %v", svc.Deploy, change, err)
	}
	if svc, _, err = s.SetImage(ctx, "default", "", "bot", "bot:2", t0); err != nil || svc.Deploy.Number != 2 {
		t.Fatalf("deploy %d, %v", svc.Deploy.Number, err)
	}
	out := finish(t, s, svc, 2, DeployFailed, "it crashed")
	if out.RolledBackTo != 1 || out.Service.Spec.Image != "bot:1" || !out.Service.Spec.StopFirst {
		t.Fatalf("rolled back to %+v", out.Service.Spec)
	}

	// Pinned to another server, it would run on both for a moment.
	_, _, err = s.PutService(ctx, "default", "", out.Service.Spec, ServiceOptions{PinnedNode: "n2"}, t0)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "dok move bot") {
		t.Errorf("pinned elsewhere: %v", err)
	}
}

// A first domain is a deploy, since it changes DOKFORGE_PUBLIC_URL; more
// domains, and the pin, are not.
func TestDomainDeploys(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	spec := workload.Spec{Name: "web", Image: "app:1"}
	put(t, s, "default", spec, "")
	svc, _, err := s.PutService(ctx, "default", "", spec, ServiceOptions{Domains: []Domain{{Host: "app.example.com"}}}, t0)
	if err != nil || svc.Deploy.Number != 2 || svc.Workload().Env[VarPublicURL] != "https://app.example.com" {
		t.Fatalf("first domain: deploy %d, %v", svc.Deploy.Number, err)
	}
	svc, _, err = s.PutService(ctx, "default", "", spec,
		ServiceOptions{Domains: []Domain{{Host: "app.example.com"}, {Host: "www.example.com"}}, PinnedNode: "n1"}, t0)
	if err != nil || svc.Deploy.Number != 2 || len(svc.Domains) != 2 {
		t.Fatalf("second domain: deploy %d, %v", svc.Deploy.Number, err)
	}
}

func TestFirstDeployFailureAndRetry(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	spec := workload.Spec{Name: "api", Image: "api:missing"}
	svc, _ := put(t, s, "default", spec, "")
	out := finish(t, s, svc, 1, DeployFailed, "pull api:missing: not found")
	if !out.Settled || out.RolledBackTo != 0 || out.RollbackError != "" {
		t.Fatalf("outcome = %+v", out)
	}
	// Running the same spec again retries it, and tells the node.
	gen := generation(t, s, "n1")
	svc, change := put(t, s, "default", spec, "")
	if svc.Deploy.Number != 2 || svc.Deploy.Status != DeployPending || len(change.Nodes) != 1 || generation(t, s, "n1") != gen+1 {
		t.Fatalf("retry: deploy %+v, change %+v", svc.Deploy, change)
	}
}

func TestManualRollback(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	spec := func(image string) workload.Spec { return workload.Spec{Name: "web", Image: image} }

	if _, _, err := s.Rollback(ctx, "default", "", "web", 0, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing service: %v", err)
	}
	svc, _ := put(t, s, "default", spec("app:1"), "")
	finish(t, s, svc, 1, DeploySucceeded, "")
	if _, _, err := s.Rollback(ctx, "default", "", "web", 0, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nothing to roll back to: %v", err)
	}
	put(t, s, "default", spec("app:2"), "")
	finish(t, s, svc, 2, DeploySucceeded, "")
	put(t, s, "default", spec("app:3"), "")
	finish(t, s, svc, 3, DeployFailed, "") // rolls back to 2 as deploy 4
	finish(t, s, svc, 4, DeploySucceeded, "")

	// Without --to: the newest succeeded deploy before the latest one.
	rolled, change, err := s.Rollback(ctx, "default", "", "web", 0, t0.Add(time.Minute))
	if err != nil || rolled.Spec.Image != "app:2" || rolled.Deploy.Number != 5 || rolled.Deploy.RollbackOf != 2 ||
		rolled.Deploy.Automatic || len(change.Nodes) != 1 {
		t.Fatalf("rollback = %+v, %+v, %v", rolled.Deploy, change, err)
	}
	finish(t, s, svc, 5, DeploySucceeded, "")
	rolled, _, err = s.Rollback(ctx, "default", "", "web", 1, t0)
	if err != nil || rolled.Spec.Image != "app:1" || rolled.Deploy.RollbackOf != 1 {
		t.Fatalf("rollback to 1 = %+v, %v", rolled, err)
	}
	if _, _, err := s.Rollback(ctx, "default", "", "web", 3, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("rollback to a failed deploy: %v", err)
	}
	if _, _, err := s.Rollback(ctx, "default", "", "web", 99, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rollback to a missing deploy: %v", err)
	}
	if _, err := s.ListDeploys(ctx, "default", "", "nope", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("list for a missing service: %v", err)
	}
	if ds, _ := s.ListDeploys(ctx, "default", "", "web", 2); len(ds) != 2 || ds[0].Number != 6 {
		t.Fatalf("limit: %+v", ds)
	}
}
