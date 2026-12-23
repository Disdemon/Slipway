package convert

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/compose"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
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
	if f := c.Files["slipway.toml"]; !strings.Contains(f, `DB_PASSWORD = "${{app-db.POSTGRES_PASSWORD}}"`) || !strings.Contains(f, `DB_HOST = "${{app-db.SLIPWAY_PRIVATE_HOST}}"`) {
		t.Errorf("%s", f)
	}
	if strings.Contains(c.Files["template.toml"], "show") {
		t.Error("shows a password nobody types")
	}
}
