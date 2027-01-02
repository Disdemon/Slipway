package convert

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/templates"
)

func parse(t *testing.T, src string) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(src), &n); err != nil {
		t.Fatal(err)
	}
	return n.Content[0]
}

const withJob = `
services:
  app:
    image: example/app:1
    environment: [DB=db, KEY=x]
    volumes: [config:/config]
    depends_on:
      db: {condition: service_healthy}
      migrate: {condition: service_completed_successfully}
  migrate:
    image: example/app:1
    command: ["sh", "-c", "node migrate.js && echo $$HOME"]
    environment: [DB=db]
    volumes: [config:/config]
  db:
    image: postgres:17
    restart: on-failure
`

// A migration that the app waits for becomes its pre-deploy command, and
// nothing is left of it that DokForge would keep restarting.
func TestJobs(t *testing.T) {
	root := parse(t, withJob)
	got, _ := Jobs(root)
	if len(got) != 1 || got["app"] != "node migrate.js && echo $HOME" {
		t.Errorf("%q", got)
	}
	out, err := yaml.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "migrate") || strings.Contains(string(out), "on-failure") || !strings.Contains(string(out), "service_healthy") {
		t.Errorf("left:\n%s", out)
	}
	// It keeps the folder it ran in.
	at := parse(t, strings.Replace(withJob, "  migrate:\n", "  migrate:\n    working_dir: /app/db\n", 1))
	if got, _ := Jobs(at); got["app"] != "cd /app/db && node migrate.js && echo $HOME" {
		t.Errorf("in a folder: %q", got)
	}
	// One that is more than another command of the app stays a service, and
	// the app goes on waiting for it.
	for _, change := range [][2]string{
		{"  migrate:\n    image: example/app:1", "  migrate:\n    image: busybox:1"},
		{"environment: [DB=db]", "environment: [DB=db, OTHER=1]"},
		{"    volumes: [config:/config]\n  db:", "    volumes: [config:/config, own:/own]\n  db:"},
		{`["sh", "-c", "node migrate.js && echo $$HOME"]`, `["run", "${WHAT}"]`},
		{"    command: [\"sh\", \"-c\", \"node migrate.js && echo $$HOME\"]\n", ""},
	} {
		root := parse(t, strings.Replace(withJob, change[0], change[1], 1))
		if got, _ := Jobs(root); len(got) != 0 {
			t.Errorf("%q: %q", change[1], got)
		}
		out, err := yaml.Marshal(root)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), "service_completed_successfully") || !strings.Contains(string(out), "  migrate:") {
			t.Errorf("%q left:\n%s", change[1], out)
		}
	}
}

func TestReachable(t *testing.T) {
	app := templates.Part{Name: "app", Port: 80, Uses: []string{"app-db"}}
	db := templates.Part{Name: "app-db", Engine: "postgres"}
	worker := templates.Part{Name: "app-worker", Image: "example/app:1", Uses: []string{"app-db"}}
	cache := templates.Part{Name: "app-cache", Image: "valkey/valkey:8"}
	if err := reachable([]templates.Part{app, db, worker}); err != nil {
		t.Error(err)
	}
	if err := reachable([]templates.Part{app, db, cache}); err == nil || !strings.Contains(err.Error(), "app-cache") {
		t.Errorf("a cache nothing names: %v", err)
	}
}

func TestFix(t *testing.T) {
	root := parse(t, "services:\n  immich:\n    environment: [TZ=UTC]\n")
	Fix("immich", root)
	if got := items(MapValue(MapValue(root, "services"), "immich"), "environment"); len(got) != 4 || got[1] != "DB_HOSTNAME" {
		t.Errorf("%v", got)
	}
}

// What a service needs is there before it, as a server deploys one after
// another; a helper that fixes permissions is done first.
func TestInOrder(t *testing.T) {
	root := parse(t, `
services:
  proxy: {image: "example/proxy:1", depends_on: [app, gone]}
  app:
    image: example/app:1
    depends_on:
      db: {condition: service_healthy}
      fix-perms: {condition: service_started}
      tools: {}
  fix-perms: {image: "busybox:1", restart: "no"}
  tools: {image: "example/tools:1", restart: "no"}
  db: {image: "postgres:17"}
`)
	if got, _ := Jobs(root); len(got) != 0 {
		t.Errorf("%q", got)
	}
	services := MapValue(root, "services")
	until := func(service, on string) string {
		how := MapValue(MapValue(MapValue(services, service), "depends_on"), on)
		if c := MapValue(how, "condition"); c != nil {
			return c.Value
		}
		return ""
	}
	for _, c := range [][3]string{
		{"proxy", "app", "service_healthy"}, {"proxy", "gone", ""}, {"app", "db", "service_healthy"},
		{"app", "fix-perms", "service_completed_successfully"}, {"app", "tools", "service_healthy"},
	} {
		if got := until(c[0], c[1]); got != c[2] {
			t.Errorf("%s waits for %s until %q, not %q", c[0], c[1], got, c[2])
		}
	}
}

// A service can have its variables as a list or a map, and depends_on too.
// What another catalogue calls differently is left alone.
func TestOverlay(t *testing.T) {
	root := parse(t, `
app:
  image: example/app:1
  environment: [OLD=1, KEEP=2, GONE=3]
  depends_on: [db]
worker:
  environment: {OLD: "1", GONE: "3"}
  depends_on: {db: {condition: service_healthy}}
`)
	overlay(root, parse(t, `
app:
  image: example/app:2
  environment: {OLD: new, GONE: null, MORE: ""}
  depends_on: [db, cache]
worker:
  environment: ["OLD=new=er"]
  depends_on: [cache]
cache: {image: "redis:7"}
`))
	out, err := yaml.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"image: example/app:2", "[KEEP=2, OLD=new, MORE=]", "[db, db, cache]", `GONE: "3", OLD: new=er`,
		"{db: {condition: service_healthy}, cache: {}}", `cache: {image: "redis:7"}`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %s in:\n%s", want, out)
		}
	}
	other := parse(t, "services:\n  another: {image: \"example/castopod:1\"}\n")
	Fix("castopod", other)
	if n := MapValue(other, "services"); len(n.Content) != 2 {
		t.Errorf("a service was added: %d", len(n.Content)/2)
	}
}

// A migration that becomes the app's own first step leaves what it waited for
// to the app, and those that waited for it to wait for the app.
func TestJobsHandOver(t *testing.T) {
	root := parse(t, `
services:
  migrate:
    image: example/app:1
    command: ["app", "migrate"]
    restart: "no"
    depends_on: {db: {condition: service_healthy}}
  app:
    image: example/app:1
    depends_on:
      migrate: {condition: service_completed_successfully}
      pages: {condition: service_healthy}
  worker:
    image: example/app:1
    depends_on: {migrate: {condition: service_completed_successfully}}
  pages:
    image: example/pages:1
    depends_on: {migrate: {condition: service_completed_successfully}}
  db: {image: "postgres:17"}
`)
	got, after := Jobs(root)
	if got["app"] != "app migrate" {
		t.Fatalf("%q", got)
	}
	services := MapValue(root, "services")
	for name, want := range map[string]string{"app": "pages db", "worker": "app", "pages": ""} {
		if on := strings.Join(items(MapValue(services, name), "depends_on"), " "); on != want {
			t.Errorf("%s waits for %q, not %q", name, on, want)
		}
	}
	if len(after["worker"]) != 1 {
		t.Errorf("%v", after)
	}
}
