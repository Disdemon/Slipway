package compose

import (
	"slices"
	"strings"
	"testing"
)

// A service others wait for to complete runs once, and waits for all it
// needs; the others wait for it.
func TestRunsOnce(t *testing.T) {
	f, err := Load([]byte(`
services:
  db: {image: "postgres:17", environment: {POSTGRES_PASSWORD: x}}
  bucket: {image: "minio:1"}
  setup:
    image: example/setup:1
    restart: on-failure:5
    ports: ["9000:9000"]
    depends_on: [db, bucket, gone]
  app:
    image: example/app:1
    depends_on:
      setup: {condition: service_completed_successfully}
      db: {condition: service_healthy}
      bucket: {condition: service_started}
  stays: {image: "example/app:1", restart: "no", ports: ["80:80"]}
  seed: {image: "example/seed:1", restart: "no", depends_on: [app]}
  fill: {image: "example/seed:1", deploy: {mode: replicated, restart_policy: {condition: on-failure, max_attempts: 7}}, x-dokforge-run-once: true}
  off: {image: "example/seed:1", deploy: {replicas: 0}, restart: "no"}
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{})
	by := map[string]Plan{}
	for _, p := range plans {
		by[p.Name] = p
	}
	setup, app, stays := by["setup"].Spec, by["app"].Spec, by["stays"].Spec
	if setup.Once == nil || setup.Once.Retries != 5 || !slices.Equal(setup.WaitFor, []string{"bucket", "db"}) || len(setup.Ports) != 0 {
		t.Errorf("setup: %+v", setup)
	}
	if app.Once != nil || !slices.Equal(app.WaitFor, []string{"db", "setup"}) {
		t.Errorf("app: %+v", app)
	}
	all := strings.Join(warnings, "\n")
	if stays.Once != nil || !strings.Contains(all, "stays: restart: no") || !strings.Contains(all, "setup: its ports and domains were left out") {
		t.Errorf("stays: %+v\n%s", stays, all)
	}
	seed, fill := by["seed"].Spec, by["fill"].Spec
	if seed.Once == nil || !slices.Equal(seed.WaitFor, []string{"app"}) || fill.Once == nil || fill.Once.Retries != 7 {
		t.Errorf("seed: %+v\nfill: %+v", seed, fill)
	}
	if _, ok := by["off"]; ok || !strings.Contains(all, "off: left out: the file gives it 0 replicas") {
		t.Errorf("a service with no replicas was not left out:\n%s", all)
	}
	if strings.Contains(all, "depends_on") || strings.Contains(all, "setup: restart") {
		t.Errorf("warnings:\n%s", all)
	}
}
