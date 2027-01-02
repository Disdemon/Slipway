package convert

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// The other tool may give a database's root and user one password: the app
// gets the one of the user it signs in as, every time.
func TestPasswordOrder(t *testing.T) {
	secrets := map[string]string{"MYSQL_ROOT_PASSWORD": "pw", "MYSQL_PASSWORD": "pw"}
	db := compose.Plan{Database: &state.Database{Engine: "mysql"}}
	for want, env := range map[string]map[string]string{
		"MYSQL_PASSWORD":      {"DB_USER": "app", "DB_PASSWORD": "pw"},
		"MYSQL_ROOT_PASSWORD": {"DB_USER": "root", "DB_PASSWORD": "pw"},
	} {
		plans := []compose.Plan{db, {Spec: workload.Spec{Env: env}}}
		for range 20 {
			if got := passwordOrder(secrets, plans); got[len(got)-1] != want {
				t.Fatalf("%v: %v", env, got)
			}
		}
	}
	plans := []compose.Plan{db, {Spec: workload.Spec{Env: map[string]string{"URL": "mysql://root:pw@db:3306/x"}}}}
	if got := passwordOrder(secrets, plans); got[len(got)-1] != "MYSQL_ROOT_PASSWORD" {
		t.Errorf("a root address: %v", got)
	}
}

func TestReadLogo(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, image.NewNRGBA(image.Rect(0, 0, 400, 200))); err != nil {
		t.Fatal(err)
	}
	f.Close()
	ext, data := ReadLogo(p)
	if ext != ".png" || len(data) == 0 {
		t.Fatalf("%q %d", ext, len(data))
	}
	small := filepath.Join(dir, "b.png")
	if err := os.WriteFile(small, data, 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := os.Open(small)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if c, _, err := image.DecodeConfig(g); err != nil || c.Width != 96 || c.Height != 48 {
		t.Errorf("%+v %v", c, err)
	}
	bad := filepath.Join(dir, "c.svg")
	if err := os.WriteFile(bad, []byte("<html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ext, _ := ReadLogo(bad); ext != "" {
		t.Error("read a page as a logo")
	}
}

func TestTitle(t *testing.T) {
	for name, want := range map[string]string{"wordpress-with-mysql": "WordPress with MySQL", "wordpress-without-database": "WordPress without a database",
		"open-webui": "Open WebUI", "some-app": "Some App", "umbrel": "Umbrel"} {
		if got := Title(name); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The app needs the database's address and the database a password they
// share: the database keeps it, so that it can be deployed first.
func TestSharedPassword(t *testing.T) {
	c, err := Build(App{Name: "app", Title: "App", Description: "An app.", Category: "Other", Website: "https://example.com", Source: "x", Origin: "x",
		Web: []Web{{ID: "APP", Service: "app", Port: 80}},
		Plans: []compose.Plan{
			{Name: "app", From: "app", Spec: workload.Spec{Image: "example/app:1", Env: map[string]string{"DB_HOST": "db", "DB_PASSWORD": Sentinel("PW")}}},
			{Name: "db", From: "db", Spec: workload.Spec{Image: "example/pgvector:1", Env: map[string]string{"POSTGRES_PASSWORD": Sentinel("PW")}}},
		},
		Value: func(string) (Kind, string, error) { return Secret, "alnum:32", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if f := c.Files["dokforge.toml"]; !strings.Contains(f, `DB_PASSWORD = "${{app-db.POSTGRES_PASSWORD}}"`) || !strings.Contains(f, `DB_HOST = "${{app-db.DOKFORGE_PRIVATE_HOST}}"`) {
		t.Errorf("%s", f)
	}
	if strings.Contains(c.Files["template.toml"], "show") {
		t.Error("shows a password nobody types")
	}
}

// Two databases with the same password in the file have one each, and an
// address has the one of the database it names. What needs a hand to start
// gets it: a newer MongoDB, a limit, a setting that is asked for.
func TestWhatStartsNot(t *testing.T) {
	c, err := Build(App{Name: "reelsaw", Title: "App", Description: "An app.", Category: "Other", Website: "https://example.com", Source: "x", Origin: "x",
		Web: []Web{{ID: "APP", Service: "app", Port: 80}, {ID: "WS", Service: "ws", Port: 8000}},
		Plans: []compose.Plan{
			{Name: "app", From: "app", Spec: workload.Spec{Image: "example/app:1", Env: map[string]string{"OPENAI_API_KEY": "", "MONGO": "ws", "POOLER": "http://pooler:1",
				"MAIN_URL": "postgresql://a:" + Sentinel("PW") + "@main-db:5432/a", "LOGS_URL": "postgresql://a:" + Sentinel("PW") + "@logs-db:5432/b",
				"MONGO_URL": "mongodb://mongo:27017"}}},
			{Name: "ws", From: "ws", Spec: workload.Spec{Image: "hivemq/hivemq-ce:2026.5"}},
			{Name: "pooler", From: "pooler", Spec: workload.Spec{Image: "supabase/supavisor:2.9.5"}},
			{Name: "main-db", From: "main-db", Database: &state.Database{Engine: "postgres", Version: "17"}, Secrets: map[string]string{"POSTGRES_PASSWORD": Sentinel("PW")}},
			{Name: "logs-db", From: "logs-db", Database: &state.Database{Engine: "postgres", Version: "17"}, Secrets: map[string]string{"POSTGRES_PASSWORD": Sentinel("PW")}},
			{Name: "mongo", From: "mongo", Database: &state.Database{Engine: "mongodb", Version: "8.0.17"}},
		},
		Value: func(string) (Kind, string, error) { return Secret, "alnum:32", nil }})
	if err != nil {
		t.Fatal(err)
	}
	f := c.Files["dokforge.toml"]
	for _, want := range []string{
		"${{reelsaw-main-db.POSTGRES_PASSWORD}}@${{reelsaw-main-db.", "${{reelsaw-logs-db.POSTGRES_PASSWORD}}@${{reelsaw-logs-db.",
		`version = "8.0.40"`, `nofile = "100000"`, "port = 8000", `timeout = "5m"`, `secrets = ["OPENAI_API_KEY"]`,
	} {
		if !strings.Contains(f, want) {
			t.Errorf("no %s in:\n%s", want, f)
		}
	}
	if strings.Count(f, "timeout") != 2 || !strings.Contains(c.Files["template.toml"], `key = "openai_api_key"`) {
		t.Errorf("%s\n%s", f, c.Files["template.toml"])
	}
}

// Waiting for a database does not say where it is.
func TestAfterIsNotAnAddress(t *testing.T) {
	app := App{Name: "app", Title: "App", Description: "An app.", Category: "Other", Website: "https://example.com", Source: "x", Origin: "x",
		Web: []Web{{ID: "APP", Service: "app", Port: 80}}, After: map[string][]string{"app": {"db"}},
		Plans: []compose.Plan{
			{Name: "app", From: "app", Spec: workload.Spec{Image: "example/app:1", WaitFor: []string{"db"}}},
			{Name: "db", From: "db", Database: &state.Database{Engine: "postgres", Version: "17"}},
		},
		Value: func(string) (Kind, string, error) { return Secret, "alnum:32", nil }}
	if _, err := Build(app); err == nil || !strings.Contains(err.Error(), "where app-db is") {
		t.Errorf("%v", err)
	}
	app.Plans[0].Spec.Env = map[string]string{"DB_HOST": "db"}
	c, err := Build(app)
	if err != nil || !strings.Contains(c.Files["dokforge.toml"], `wait_for = ["app-db"]`) {
		t.Errorf("%v\n%s", err, c.Files["dokforge.toml"])
	}
}

// A secret written into the file is made anew, and the image's own Prisma
// runs.
func TestOwnSecrets(t *testing.T) {
	c, err := Build(App{Name: "karakeep", Title: "App", Description: "An app.", Category: "Other", Website: "https://example.com", Source: "x", Origin: "x",
		Web: []Web{{ID: "APP", Service: "app", Port: 80}},
		Plans: []compose.Plan{
			{Name: "app", From: "app", Spec: workload.Spec{Image: "example/app:1", Env: map[string]string{"NEXTAUTH_SECRET": "public", "SETUP": "http://setup:1"}}},
			{Name: "setup", From: "setup", Spec: workload.Spec{Image: "hoppscotch/hoppscotch:1", Command: []string{"pnpx", "prisma", "migrate", "deploy"}}},
		},
		Value: func(string) (Kind, string, error) { return Secret, "alnum:32", nil }})
	if err != nil {
		t.Fatal(err)
	}
	f, m := c.Files["dokforge.toml"], c.Files["template.toml"]
	if strings.Contains(f, "public") || !strings.Contains(f, `secrets = ["NEXTAUTH_SECRET"]`) || !strings.Contains(m, `NEXTAUTH_SECRET = "alnum:48"`) ||
		!strings.Contains(f, `command = ["pnpm", "exec", "prisma", "migrate", "deploy"]`) {
		t.Errorf("%s\n%s", f, m)
	}
}

// The app waits for its setup, though its file does not say so.
func TestWaitsForSetUp(t *testing.T) {
	c, err := Build(App{Name: "affine", Title: "App", Description: "An app.", Category: "Other", Website: "https://example.com", Source: "x", Origin: "x",
		Web: []Web{{ID: "AFFINE", Service: "affine", Port: 3010}},
		Plans: []compose.Plan{
			{Name: "affine", From: "affine", Spec: workload.Spec{Image: "example/app:1"}},
			{Name: "affine-migration", From: "affine_migration", Spec: workload.Spec{Image: "example/app:1", Once: &workload.Once{Retries: 3}}},
		},
		Value: func(string) (Kind, string, error) { return Secret, "alnum:32", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if f := c.Files["dokforge.toml"]; !strings.Contains(f, `wait_for = ["affine-migration"]`) {
		t.Error(f)
	}
}

// An app's encrypted port gets no address beside its plain one, and a setup
// step of an app that is known to miss something does it.
func TestMended(t *testing.T) {
	c, err := Build(App{Name: "puppetflow", Title: "App", Description: "An app.", Category: "Other", Website: "https://example.com", Source: "x", Origin: "x",
		Web: []Web{{ID: "APP", Service: "app", Port: 9000}, {ID: "SECOND", Service: "app", Port: 9443}},
		Plans: []compose.Plan{
			{Name: "app", From: "app", Spec: workload.Spec{Image: "example/app:1"}},
			{Name: "init", From: "init", Spec: workload.Spec{Image: "busybox:1", Command: []string{"sh", "-c", "touch /framework/database.sqlite"}, Once: &workload.Once{Retries: 3}}},
		},
		Value: func(string) (Kind, string, error) { return Secret, "alnum:32", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if f := c.Files["dokforge.toml"]; strings.Contains(f, "9443") || !strings.Contains(f, `domains = ["{{domain}}:9000"]`) || strings.Count(f, "mkdir -p") != 1 || !strings.Contains(f, "/framework/framework/views && touch /framework/database.sqlite") {
		t.Error(f)
	}
}

// A key people type is a secret, which others refer to, and is not shown back
// to them. Build gives the same the second time.
func TestTypedKeys(t *testing.T) {
	app := App{Name: "reelsaw", Title: "App", Description: "An app.", Category: "Other", Website: "https://example.com", Source: "x", Origin: "x",
		Web:    []Web{{ID: "APP", Service: "app", Port: 80}},
		Inputs: []Input{{Name: "ADMIN_PASSWORD", Required: true}, {Name: "AWS_ACCESS_KEY_ID", Required: true}},
		Plans: []compose.Plan{
			{Name: "app", From: "app", Spec: workload.Spec{Image: "example/app:1", Env: map[string]string{
				"ADMIN_PASSWORD": InputSentinel("ADMIN_PASSWORD"), "AWS_ID": InputSentinel("AWS_ACCESS_KEY_ID"), "OPENAI_API_KEY": ""}}},
			{Name: "worker", From: "worker", Spec: workload.Spec{Image: "example/app:1", Env: map[string]string{"LOGIN": "admin:" + InputSentinel("ADMIN_PASSWORD")}}},
		},
		Value: func(string) (Kind, string, error) { return Secret, "alnum:32", nil }}
	for range 2 {
		c, err := Build(app)
		if err != nil {
			t.Fatal(err)
		}
		f, m := c.Files["dokforge.toml"], c.Files["template.toml"]
		if !strings.Contains(f, `secrets = ["ADMIN_PASSWORD", "OPENAI_API_KEY"]`) || !strings.Contains(f, `AWS_ID = "{{aws_access_key_id}}"`) ||
			!strings.Contains(f, `LOGIN = "admin:${{reelsaw.ADMIN_PASSWORD}}"`) {
			t.Error(f)
		}
		if !strings.Contains(m, `ADMIN_PASSWORD = "input:admin_password"`) || !strings.Contains(m, `OPENAI_API_KEY = "input:openai_api_key"`) ||
			strings.Count(m, `kind = "secret"`) != 2 || strings.Contains(m, "show") {
			t.Error(m)
		}
	}
}
