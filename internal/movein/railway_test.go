package movein

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/movein/moveintest"
	"github.com/Disdemon/DokForge/internal/state"
)

func TestReadRailway(t *testing.T) {
	s, err := Read(context.Background(), Railway, moveintest.Railway(t, "testdata/railway.json", "the-key").URL, "the-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Projects) != 1 || s.Projects[0].Here != "shop" || len(s.Projects[0].Environments) != 1 || s.Host != "railway.com" {
		t.Fatalf("%+v", s.Projects)
	}
	e := s.Projects[0].Environments[0]
	if e.Shared["SHARED_REGION"] != "eu" || e.Shared["SHARED_NAME"] != "eu-shop" {
		t.Errorf("shared: %v", e.Shared)
	}
	items, at := map[string]*Item{}, map[string]Place{}
	for _, it := range e.Items {
		items[it.Service] = it
		if it.Problem == "" {
			for _, h := range it.Hosts {
				at[h] = it.Place()
			}
		}
	}
	notes := func(name string) string { return strings.Join(items[name].Notes, "\n") }
	env := func(name string, want map[string]string) {
		t.Helper()
		got := items[name].Recreate(at).Spec.Env
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %s is %q, not %q", name, k, got[k], v)
			}
		}
	}

	db := items["postgres"]
	if d := db.Recreate(at); d.Options.Database == nil || d.Options.Database.Version != "16" || d.Options.InitialSecrets["POSTGRES_PASSWORD"] != "fake-pg-pass" ||
		d.Spec.Env["PGDATA"] != "" || db.OpenAt != "demo.proxy.rlwy.net" || db.Port != 41234 {
		t.Errorf("postgres: %+v %+v", d, db)
	}
	env("postgres", map[string]string{"POSTGRES_USER": "postgres", "PGHOST": "${{postgres.DOKFORGE_PRIVATE_HOST}}",
		"DATABASE_URL":        "postgresql://${{postgres.PGUSER}}:${{postgres.POSTGRES_PASSWORD}}@${{postgres.DOKFORGE_PRIVATE_HOST}}:5432/${{postgres.PGDATABASE}}",
		"DATABASE_PUBLIC_URL": "postgresql://${{postgres.PGUSER}}:${{postgres.POSTGRES_PASSWORD}}@${{postgres.DOKFORGE_PRIVATE_HOST}}:5432/${{postgres.PGDATABASE}}"})
	env("redis", map[string]string{"REDISPASSWORD": "${{redis.REDIS_PASSWORD}}"})
	if c := items["redis"].Recreate(at); c.Options.InitialSecrets["REDIS_PASSWORD"] != "fake-redis-pass" {
		t.Errorf("redis: %+v", c.Options)
	}

	env("api", map[string]string{"DATABASE_URL": "${{postgres.DATABASE_URL}}", "CACHE": "${{redis.REDIS_URL}}", "REGION": "${{shared.SHARED_REGION}}",
		"SELF": "${{api.LOG_LEVEL}}", "PORT": "3000", "WEB": "https://web-production-3c4d.up.railway.app", "S3_NAME": "uploads-x1",
		"WRITTEN": "postgres://postgres:${{postgres.POSTGRES_PASSWORD}}@${{postgres.DOKFORGE_PRIVATE_HOST}}:5432/railway", "LEGACY_DB": "${{mysql.MYSQL_URL}}",
		"RAILPACK_START_CMD": "npm start", "RAILPACK_BUILD_CMD": "npm run build"})
	api := items["api"].Recreate(at)
	if g := api.Options.Git; g.Repository != "https://github.com/demo-owner/shop" || g.Branch != "release" || g.Context != "apps/api" || g.Builder != "" ||
		g.WaitForCI == nil || !slices.Equal(g.Watch, []string{"apps/api/**", "**/*.lock", "!docs/**"}) {
		t.Errorf("api: %+v", g)
	}
	if api.Replicas != 2 || api.Spec.MemoryBytes != 512<<20 || api.Spec.CPUMillis != 500 || api.Spec.PreDeploy.Command != "npm run migrate" ||
		!slices.Equal(api.Spec.Entrypoint, []string{"/bin/sh", "-c", "npm start"}) || api.Spec.Health.Port != 3000 || api.Options.InitialSecrets["S3_KEY"] != "fake-bucket-key" {
		t.Errorf("api: %+v", api)
	}
	if got := items["api"].Sealed; !slices.Equal(got, []string{"PAY", "SEAL", "STRIPE_KEY"}) {
		t.Errorf("sealed: %v", got)
	}
	if n := notes("api"); !strings.Contains(n, "PAY, SEAL, STRIPE_KEY") || !strings.Contains(n, "LOST refers to nobody.THING") || !strings.Contains(n, "WEB still leads to") {
		t.Errorf("api: %s", n)
	}
	if a := items["api"].Addresses; len(a) != 1 || a[0].Host != "api.example.com" || a[0].Port != 3000 || items["api"].Public {
		t.Errorf("api: %+v", a)
	}

	env("web-app", map[string]string{"API": "http://${{api.DOKFORGE_PRIVATE_HOST}}:${{api.PORT}}", "PORT": "8080", "NEXT_PUBLIC_KEY": "pk_1"})
	web := items["web-app"].Recreate(at)
	if web.Options.Git.Dockerfile != "apps/web/Dockerfile" || web.Options.Git.Builder != state.BuilderDockerfile || !items["web-app"].Public ||
		items["web-app"].PublicPort != 8080 || web.Spec.Entrypoint[2] != "node server.js" {
		t.Errorf("web: %+v", web)
	}

	// What refers to one that is left out is left out too, and said.
	if got := items["web-app"].Sealed; !slices.Equal(got, []string{"PAY_TOO"}) || web.Spec.Env["PAY_TOO"] != "" {
		t.Errorf("web sealed: %v", got)
	}

	cron := items["nightly"].Recreate(at)
	if j := items["nightly"].Jobs; cron.Spec.Once == nil || len(j) != 1 || j[0].Command != "node report.js --all" || j[0].Schedule != "0 2 * * *" ||
		strings.Contains(strings.Join(cron.Spec.Entrypoint, " "), "report") {
		t.Errorf("nightly: %+v %+v", cron.Spec, j)
	}
	if v := items["uptime"].Recreate(at).Spec.Volumes; len(v) != 1 || v[0].Path != "/app/data" {
		t.Errorf("uptime: %+v", v)
	}
	if my := items["mysql"].Recreate(at); my.Options.Database == nil || my.Options.Database.Engine != state.EngineMySQL || !strings.Contains(notes("mysql"), "second copy") {
		t.Errorf("mysql: %+v", my)
	}
	for name, want := range map[string]string{"hook": "function", "uploaded": "uploaded", "mysql-proxy": "a part of a database", "uploads": "files stay at Railway"} {
		if it := items[name]; it == nil || !strings.Contains(it.Problem, want) {
			t.Errorf("%s: %+v", name, it)
		}
	}
	if len(items) != 11 {
		t.Errorf("%d items", len(items))
	}

	// What does not come along is still reached where it is.
	delete(at, byID+"s-db")
	delete(at, "postgres.railway.internal")
	if got := items["nightly"].Recreate(at).Options.InitialSecrets["DATABASE_URL"]; got != "postgresql://postgres:fake-pg-pass@postgres.railway.internal:5432/railway" {
		t.Errorf("without the database: %q", got)
	}
}

// A database whose password nobody can read gets one of its own, and what
// refers to it still works.
func TestRailwaySealedPassword(t *testing.T) {
	b, err := os.ReadFile("testdata/railway.json")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "railway.json")
	text := strings.ReplaceAll(string(b), `"POSTGRES_PASSWORD": "fake-pg-pass"`, `"POSTGRES_PASSWORD": null`)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Read(context.Background(), Railway, moveintest.Railway(t, file, "the-key").URL, "the-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	it := s.Projects[0].Environments[0].Items[0]
	made := it.Recreate(nil)
	if it.Service != "postgres" || len(it.Sealed) != 0 || made.Options.InitialSecrets["POSTGRES_PASSWORD"] != "" || made.Spec.Env["PGPASSWORD"] != "${{postgres.POSTGRES_PASSWORD}}" ||
		!strings.Contains(strings.Join(it.Notes, " "), "gets a new one here") {
		t.Errorf("%+v %+v", it, made)
	}
}

func TestRailwayRefusals(t *testing.T) {
	read := func(url, key string) string {
		_, err := Read(context.Background(), Railway, url, key, nil)
		var e *Error
		if !errors.As(err, &e) {
			t.Fatalf("%v", err)
		}
		return e.Message
	}
	if m := read(moveintest.Railway(t, "testdata/railway.json", "the-key").URL, "another"); !strings.Contains(m, "project token is not enough") {
		t.Error(m)
	}
	for code, want := range map[int]string{http.StatusTooManyRequests: "an hour", http.StatusBadRequest: "newer version of DokForge", http.StatusUnauthorized: "does not accept this key"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{}`))
		}))
		if m := read(srv.URL, "the-key"); !strings.Contains(m, want) {
			t.Errorf("%d: %s", code, m)
		}
		srv.Close()
	}
}

func TestRailwayEngine(t *testing.T) {
	for image, want := range map[string]string{
		"ghcr.io/railwayapp-templates/postgres-ssl:17": "postgres:17", "ghcr.io/railwayapp-templates/postgres-ssl": "postgres", "mysql:9.4": "mysql:9.4",
		"docker.io/library/mongo:8": "mongo:8", "bitnami/redis:7.2.5": "redis:7.2.5", "ghcr.io/someone/postgres:17": "", "pgvector/pgvector:pg17": "",
		"ghcr.io/railwayapp-templates/mysql-ha/haproxy:3": "", "nginx": "", "": "",
	} {
		if _, got := railwayEngine(image); got != want {
			t.Errorf("%s: %q, not %q", image, got, want)
		}
	}
}
