package state

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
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
		if _, err := s.pool.Exec(ctx, "UPDATE "+name+` SET spec = jsonb_set(spec, '{image}', '"dokforge.local/default-api:b1-abc"') `+where+" = $1", built.ID); err != nil {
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

// The list of images a server may delete goes to it with every change, so it
// must not grow for ever, nor lose what a server still has to delete later.
func TestPruneDeployedImages(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	spec := func(image string) workload.Spec { return workload.Spec{Name: "web", Image: image} }
	var web Service
	for i, img := range []string{"app:1", "app:2", "app:3", "app:4", "app:5"} {
		web, _ = put(t, s, "default", spec(img), "")
		finish(t, s, web, i+1, DeploySucceeded, "")
	}
	if _, err := s.pool.Exec(ctx, "UPDATE deployed_images SET last_deployed_at = $1", t0); err != nil {
		t.Fatal(err)
	}
	known := func(at time.Time, want ...string) {
		t.Helper()
		if err := s.PruneDeployedImages(ctx, at); err != nil {
			t.Fatal(err)
		}
		if got, err := s.DeployedImages(ctx); err != nil || !slices.Equal(got, want) {
			t.Errorf("at %s: %q, %v, want %q", at, got, err, want)
		}
	}
	// The servers keep 3 to 5, so those count as used until then.
	known(t0.Add(ForgetImages-time.Hour), "app:1", "app:2", "app:3", "app:4", "app:5")
	known(t0.Add(ForgetImages+time.Hour), "app:3", "app:4", "app:5")
	// Once the service is gone they have their time too.
	if _, err := s.DeleteService(ctx, "default", "", "web"); err != nil {
		t.Fatal(err)
	}
	known(t0.Add(2*ForgetImages-2*time.Hour), "app:3", "app:4", "app:5")
	known(t0.Add(2*ForgetImages + 2*time.Hour))

	if _, err := s.pool.Exec(ctx, `INSERT INTO deployed_images (image, last_deployed_at)
		SELECT 'many:' || i, $1::timestamptz + i * interval '1 second' FROM generate_series(1, $2::int) i`, t0, MaxKnownImages+10); err != nil {
		t.Fatal(err)
	}
	got, err := s.DeployedImages(ctx)
	if err != nil || len(got) != MaxKnownImages || slices.Contains(got, "many:10") || !slices.Contains(got, "many:11") {
		t.Errorf("%d images, %v", len(got), err)
	}
}
