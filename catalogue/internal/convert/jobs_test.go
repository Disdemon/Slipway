package convert

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/Slipway/templates"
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
// nothing is left of it that Slipway would keep restarting.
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
