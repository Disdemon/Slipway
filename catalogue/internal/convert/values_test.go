package convert

import (
	"maps"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestRefer(t *testing.T) {
	const ref = "${{app-db.POSTGRES_PASSWORD}}"
	for _, c := range []struct {
		key, value, want string
		ok               bool
	}{
		{"DB_PASS", "app", ref, true},
		{"DB_USER", "app", "", false},
		{"DATABASE_URL", "postgres://app:app@db:5432/app", "postgres://app:" + ref + "@db:5432/app", true},
		{"DB", "Host=db;Username=app;Password=app;Database=app", "Host=db;Username=app;Password=" + ref + ";Database=app", true},
		{"NAME", "my app", "", false},
	} {
		got, ok := refer(c.key, c.value, "app", ref)
		if ok != c.ok || ok && got != c.want {
			t.Errorf("%s=%s: %q, %v", c.key, c.value, got, ok)
		}
	}
}

func TestThroughVariables(t *testing.T) {
	for name, c := range map[string]struct {
		args, want []string
		env        map[string]string
	}{
		"nothing filled in": {[]string{"serve", "$X"}, []string{"serve", "$X"}, map[string]string{}},
		"its own secret":    {[]string{"redis-server", "--requirepass", "${{app.REDIS_PASSWORD}}"}, []string{"sh", "-c", `exec 'redis-server' '--requirepass' "${REDIS_PASSWORD}"`}, map[string]string{}},
		"another's": {[]string{"sh", "-c", "run --key ${{web.KEY}} --at {{domain}}"}, []string{"sh", "-c", "run --key ${KEY} --at ${DOKFORGE_INPUT_DOMAIN}"},
			map[string]string{"KEY": "${{web.KEY}}", "DOKFORGE_INPUT_DOMAIN": "{{domain}}"}},
	} {
		env := map[string]string{}
		if err := throughVariables(&c.args, env, "app"); err != nil || !slices.Equal(c.args, c.want) || !maps.Equal(env, c.env) {
			t.Errorf("%s: %q, %v, %v", name, c.args, env, err)
		}
	}
	for name, c := range map[string]struct {
		args []string
		env  map[string]string
	}{
		"no shell":        {[]string{"serve", "${{web.KEY}}"}, nil},
		"in quotes":       {[]string{"sh", "-c", "echo '${{web.KEY}}'"}, nil},
		"means something": {[]string{"sh", "-c", "echo ${{web.KEY}}"}, map[string]string{"KEY": "other"}},
	} {
		env := maps.Clone(c.env)
		if env == nil {
			env = map[string]string{}
		}
		if err := throughVariables(&c.args, env, "app"); err == nil {
			t.Errorf("%s: %q", name, c.args)
		}
	}
}

func TestRelax(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("image: app:1\nplatform: linux/amd64\nhostname: app\nvolumes: [\"./data/media:/media\", \"./conf:/etc/app:ro\", \"./app.conf:/app.conf\"]\n"), &doc); err != nil {
		t.Fatal(err)
	}
	body := doc.Content[0]
	Relax(body)
	want := []string{"data-media:/media", "./conf:/etc/app:ro", "./app.conf:/app.conf"}
	if got := items(body, "volumes"); !slices.Equal(got, want) || text(body, "platform") != "" || text(body, "hostname") != "app" {
		t.Errorf("volumes %v, platform %q, hostname %q", got, text(body, "platform"), text(body, "hostname"))
	}
}
