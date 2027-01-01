package state

import (
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/workload"
)

func TestDeployImages(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	spec := func(name, image string) workload.Spec { return workload.Spec{Name: name, Image: image} }

	// web: five deploys; 1, 2, 3 and 4 succeed, 5 fails.
	var web Service
	for i, img := range []string{"app:1", "app:2", "app:3", "app:4", "app:5"} {
		web, _ = put(t, s, "default", spec("web", img), "")
		status := DeploySucceeded
		if i == 4 {
			status = DeployFailed
		}
		finish(t, s, web, i+1, status, "")
	}
	// The failure rolled web back to app:4, as deploy 6.
	db, _ := put(t, s, "default", spec("db", "docker.io/library/postgres:17"), "")
	built, _ := put(t, s, "default", spec("api", "app:1"), "")
	for _, table := range []string{"services WHERE id", "deploys WHERE service_id"} {
		name, where, _ := strings.Cut(table, " ")
		if _, err := s.pool.Exec(ctx, "UPDATE "+name+` SET spec = jsonb_set(spec, '{image}', '"slipway.local/default-api:b1-abc"') `+where+" = $1", built.ID); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.RecentDeployImages(ctx, []string{web.ID, db.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Of web, the newest deploy (6, app:4, still pending) and the last three
	// that succeeded (4, 3, 2); db's only deploy.
	if want := []string{"app:2", "app:3", "app:4", "docker.io/library/postgres:17"}; !slices.Equal(got, want) {
		t.Errorf("RecentDeployImages = %q, want %q", got, want)
	}
	if got, err := s.RecentDeployImages(ctx, nil); err != nil || got != nil {
		t.Errorf("no services: %q, %v", got, err)
	}

	// Every image deployed, built ones aside, even after its service goes.
	if _, err := s.DeleteService(ctx, "default", "", "db"); err != nil {
		t.Fatal(err)
	}
	all, err := s.DeployedImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"app:1", "app:2", "app:3", "app:4", "app:5", "docker.io/library/postgres:17"}; !slices.Equal(all, want) {
		t.Errorf("DeployedImages = %q, want %q", all, want)
	}
}
