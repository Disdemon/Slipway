package movein

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// old serves the answers of a platform, written after its source, to whoever
// has the key.
func old(t *testing.T, platform string, change func(map[string]json.RawMessage)) *httptest.Server {
	t.Helper()
	b, err := os.ReadFile("testdata/" + platform + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(b, &answers); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(answers)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("%s %s: it must only read", r.Method, r.URL)
		}
		if r.Header.Get("x-api-key") != "the-key" && r.Header.Get("Authorization") != "Bearer the-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Unauthorized"}`))
			return
		}
		a, ok := answers[r.URL.RequestURI()]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not found"}`))
			return
		}
		_, _ = w.Write(a)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func read(t *testing.T, platform string) map[string]*Item {
	t.Helper()
	s, err := Read(context.Background(), platform, old(t, platform, nil).URL, "the-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Projects) != 1 || s.Projects[0].Here != "shop" || len(s.Projects[0].Environments) != 1 || s.Projects[0].Environments[0].Here != "production" || s.Version == "" {
		b, _ := json.MarshalIndent(s, "", " ")
		t.Fatalf("%s", b)
	}
	e := s.Projects[0].Environments[0]
	if e.Shared["SHARED_REGION"] != "eu" {
		t.Errorf("shared: %v", e.Shared)
	}
	out := map[string]*Item{}
	for _, it := range e.Items {
		if it.Problem != "" {
			t.Errorf("%s: %s", it.Name, it.Problem)
		}
		out[it.Service] = it
	}
	return out
}

func places(items map[string]*Item) map[string]Place {
	out := map[string]Place{}
	for _, it := range items {
		for _, h := range it.Hosts {
			out[h] = it.Place()
		}
	}
	return out
}

// Both samples have the same apps, so they end up the same here.
func TestRead(t *testing.T) {
	for _, platform := range []string{Dokploy, Coolify} {
		t.Run(platform, func(t *testing.T) {
			items := read(t, platform)
			at := places(items)

			db := items["main-db"].Recreate(at)
			if d := db.Options.Database; d == nil || d.Engine != state.EnginePostgres || !strings.HasPrefix(d.Version, "18") {
				t.Errorf("database: %+v", d)
			}
			if db.Spec.Env["POSTGRES_USER"] != "shop" || db.Options.InitialSecrets["POSTGRES_PASSWORD"] != "fake-pg-pass" {
				t.Errorf("database: %+v %v", db.Spec.Env, db.Options.InitialSecrets)
			}
			if c := items["cache"].Recreate(at); c.Options.InitialSecrets["REDIS_PASSWORD"] != "fake-redis-pass" || items["cache"].Port != 16379 || items["cache"].Engine != "redis" {
				t.Errorf("cache: %+v", c.Options)
			}

			api := items["api"].Recreate(at)
			if g := api.Options.Git; g == nil || g.Repository != "https://git.example.com/demo/api.git" || g.Builder != state.BuilderDockerfile || g.Dockerfile != "Dockerfile" ||
				g.Context != "" || !slices.Equal(g.Watch, []string{"src/**"}) {
				t.Errorf("api: %+v", g)
			}
			if got := api.Spec.Env["DATABASE_URL"]; got != "postgres://shop:${{main-db.POSTGRES_PASSWORD}}@${{main-db.DOKFORGE_PRIVATE_HOST}}:5432/shop" {
				t.Errorf("DATABASE_URL: %q", got)
			}
			if api.Spec.Env["REGION"] != "${{shared.SHARED_REGION}}" {
				t.Errorf("REGION: %v", api.Spec.Env)
			}
			if api.Options.InitialSecrets["NPM_TOKEN"] != "fake-token" || api.Options.BuildVars["NPM_TOKEN"] != state.ScopeBuildOnly {
				t.Errorf("NPM_TOKEN: %+v", api.Options)
			}
			if api.Spec.MemoryBytes != 512<<20 || api.Spec.CPUMillis != 500 {
				t.Errorf("limits: %d %d", api.Spec.MemoryBytes, api.Spec.CPUMillis)
			}
			if h := api.Spec.Health; h == nil || h.Path != "/health" || h.Port != 8080 {
				t.Errorf("health: %+v", h)
			}
			if a := items["api"].Addresses; len(a) != 1 || a[0].Host != "api.example.com" || a[0].Path != "" || a[0].Port != 8080 {
				t.Errorf("addresses: %+v", a)
			}
			if j := items["api"].Jobs; len(j) != 1 || j[0].Command != "node report.js" || j[0].Schedule != "0 2 * * *" {
				t.Errorf("jobs: %+v", j)
			}

			web := items["web"].Recreate(at)
			if g := web.Options.Git; g.Repository != "https://github.com/demo-owner/web" || g.Builder != state.BuilderRailpack {
				t.Errorf("web: %+v", g)
			}
			if web.Spec.Env["RAILPACK_START_CMD"] != "npm start" || web.Options.BuildVars["RAILPACK_BUILD_CMD"] != state.ScopeBuildOnly || web.Spec.Env["PORT"] != "3000" {
				t.Errorf("web: %v %v", web.Spec.Env, web.Options.BuildVars)
			}

			up := items["uptime"].Recreate(at)
			if up.Spec.Image != "louislam/uptime-kuma:1" || len(up.Spec.Volumes) != 2 || up.Spec.Volumes[0].Path != "/app/data" || up.Spec.Volumes[1].Path != "/host-logs" ||
				len(up.Spec.Files) != 1 || up.Spec.Env[up.Spec.Files[0].Variable] != "debug: false\n" {
				t.Errorf("uptime: %+v", up.Spec)
			}
			if notes := strings.Join(items["uptime"].Notes, " "); !strings.Contains(notes, "/var/log/uptime") {
				t.Errorf("no word of the server's folder: %s", notes)
			}

			name, svc := "analytics", "web"
			if platform == Coolify {
				name, svc = "plausible", "plausible"
			}
			stack := items[name].Stack(at)
			f, err := compose.Load([]byte(stack.Content), stack.Variables)
			if err != nil {
				t.Fatal(err)
			}
			plans, _ := compose.Translate(f, compose.Source{})
			plans = slices.DeleteFunc(plans, func(p compose.Plan) bool { return p.Database != nil })
			if len(plans) != 1 || plans[0].Spec.Env["BASE_URL"] != "https://stats.example.com" {
				t.Errorf("stack: %+v", plans)
			}
			if a := items[name].Addresses; len(a) != 1 || a[0].Host != "stats.example.com" || a[0].Port != 8000 || a[0].Service != svc {
				t.Errorf("stack: %+v", a)
			}
			if platform == Dokploy {
				if files := plans[0].Spec.Files; len(files) != 1 || files[0].Path != "/etc/app/app.ini" || plans[0].Spec.Env[files[0].Variable] != "price = $5\n" {
					t.Errorf("files: %+v", plans[0].Spec)
				}
				if !api.Spec.StopFirst || web.Spec.StopFirst {
					t.Errorf("stops first: api %v, web %v", api.Spec.StopFirst, web.Spec.StopFirst)
				}
				if api.Replicas != 2 || api.Spec.Env["DB_PASSWORD"] != "${{main-db.POSTGRES_PASSWORD}}" ||
					api.Spec.Env["CACHE_HOST"] != "${{cache.DOKFORGE_PRIVATE_HOST}}" || api.Options.InitialSecrets["KEY"] != "line one\nline two" {
					t.Errorf("api: %d %v %v", api.Replicas, api.Spec.Env, api.Options.InitialSecrets)
				}
				if u := items["api"].Addresses[0].Users; len(u) != 1 || u[0].Username != "team" {
					t.Errorf("users: %+v", u)
				}
			} else if plans[0].Spec.Env["SERVICE_URL_PLAUSIBLE_8000"] != "https://stats.example.com" || api.Spec.PreDeploy == nil {
				t.Errorf("stack: %v, api: %+v", plans[0].Spec.Env, api.Spec.PreDeploy)
			}
		})
	}
}

func TestRefusals(t *testing.T) {
	put := func(at, field, value string) func(map[string]json.RawMessage) {
		return func(m map[string]json.RawMessage) {
			m[at] = json.RawMessage(strings.Replace(string(m[at]), field, value, 1))
		}
	}
	for name, c := range map[string]struct {
		platform, key, want string
		change              func(map[string]json.RawMessage)
	}{
		"wrong key":          {Dokploy, "another", "does not accept this key", nil},
		"no key":             {Coolify, " ", "Give an API key", nil},
		"another platform":   {"heroku", "the-key", "not a platform", nil},
		"not Dokploy":        {Dokploy, "the-key", "There is no Dokploy", func(m map[string]json.RawMessage) { clear(m) }},
		"a web page":         {Dokploy, "the-key", "did not answer as Dokploy", func(m map[string]json.RawMessage) { m["/api/project.all"] = []byte("<html>") }},
		"key without rights": {Dokploy, "the-key", "full access", put("/api/postgres.one?postgresId=pg_demo0001", "fake-pg-pass", redacted)},
		"key that hides":     {Coolify, "the-key", "read:sensitive", put("/api/v1/databases", "postgres_password", "x")},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Read(context.Background(), c.platform, old(t, cmpOr(c.platform, Dokploy), c.change).URL, c.key, nil)
			var e *Error
			if !errors.As(err, &e) || !strings.Contains(e.Message, c.want) {
				t.Errorf("%v", err)
			}
		})
	}
}

func cmpOr(p, or string) string {
	if p != Dokploy && p != Coolify {
		return or
	}
	return p
}

// The key must not follow a redirect to another server.
func TestKeyStays(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("another server was asked, with %d headers", len(r.Header))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()
	if _, err := Read(context.Background(), Dokploy, srv.URL, "the-key", nil); err == nil || !strings.Contains(err.Error(), "another address") {
		t.Errorf("%v", err)
	}
}

func TestBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"panel.example.com":                       "https://panel.example.com",
		"203.0.113.10:3000":                       "http://203.0.113.10:3000",
		"203.0.113.10":                            "http://203.0.113.10",
		" https://panel.example.com/dashboard/x ": "https://panel.example.com",
		"ftp://panel.example.com":                 "",
		"https://someone:else@panel.example.com":  "",
		"":                                        "",
	} {
		if got, err := baseURL("Dokploy", in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
}

func TestRewrite(t *testing.T) {
	at := map[string]Place{
		"db-1a2b3c":   {Service: "db", Passwords: map[string]string{"MYSQL_PASSWORD": "user-password", "MYSQL_ROOT_PASSWORD": "root-password"}},
		"db-1a2b3c-x": {Service: "other"},
		"postgres":    {Service: "main", Passwords: map[string]string{"POSTGRES_PASSWORD": "p@ss word"}},
	}
	got := rewrite(map[string]string{
		"A": "mysql://u:user-password@db-1a2b3c:3306/x", "B": "db-1a2b3c-x", "C": "my-db-1a2b3c", "D": "user-password",
		"E": "postgres://postgres:p%40ss%20word@postgres:5432/postgres", "F": "postgres", "G": "root-password", "H": "http://db-1a2b3c.",
	}, at)
	for k, want := range map[string]string{
		"A": "mysql://u:${{db.MYSQL_PASSWORD}}@${{db.DOKFORGE_PRIVATE_HOST}}:3306/x", "B": "${{other.DOKFORGE_PRIVATE_HOST}}", "C": "my-db-1a2b3c",
		"D": "${{db.MYSQL_PASSWORD}}", "E": "postgres://postgres:p%40ss%20word@${{main.DOKFORGE_PRIVATE_HOST}}:5432/postgres", "F": "postgres",
		"G": "${{db.MYSQL_ROOT_PASSWORD}}", "H": "http://${{db.DOKFORGE_PRIVATE_HOST}}.",
	} {
		if got[k] != want {
			t.Errorf("%s: %q, not %q", k, got[k], want)
		}
	}
}

func TestSecret(t *testing.T) {
	for k, want := range map[string]bool{
		"API_KEY=abc": true, "STRIPE_SECRET=x": true, "DB_PASS=x": true, "APP_KEY=base64:x": true, "NEXT_PUBLIC_API_KEY=x": false, "TOKEN_LIFETIME=3600": false,
		"MONKEY=x": false, "KEYCLOAK_URL=https://x": false, "DATABASE_URL=postgres://a:b@c/d": true, "DATABASE_URL=postgres://a:${{db.PW}}@c/d": false,
		"USE_TOKEN=true": false, "SECRET=": false,
	} {
		key, value, _ := strings.Cut(k, "=")
		if Secret(key, value) != want {
			t.Errorf("%s: not %v", k, want)
		}
	}
}

func TestParseEnv(t *testing.T) {
	got := varMap(parseEnv("# note\r\nexport A=1 # one\nB=\"two\\nlines \\\"x\\\"\"\nC='a\nb'\nD=\nE=\"open\nA=2\nbad line\nF=a=b"))
	for k, want := range map[string]string{"A": "2", "B": "two\nlines \"x\"", "C": "a\nb", "D": "", "E": "\"open", "F": "a=b"} {
		if v, ok := got[k]; !ok || v != want {
			t.Errorf("%s: %q, not %q", k, v, want)
		}
	}
	if len(got) != 6 {
		t.Errorf("%v", got)
	}
}

func TestSources(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:a/b.git":             "https://github.com/a/b.git",
		"ssh://git@git.example.com:2222/a/b": "https://git.example.com/a/b",
		"https://github.com/a/b":             "https://github.com/a/b",
	} {
		if got, ssh := repository(in); got != want || ssh != !strings.HasPrefix(in, "https") {
			t.Errorf("%s: %s", in, got)
		}
	}
	it := &Item{Name: "x"}
	a := &dokployApp{BuildType: "dockerfile", Dockerfile: "deploy/api.Dockerfile", ContextPath: "/"}
	a.SourceType, a.Owner, a.Repository, a.Branch, a.BuildPath = "github", "o", "r", "main", "/services"
	a.application(it, parseEnv)
	if g := it.Git(); g.Context != "" || g.Dockerfile != "services/deploy/api.Dockerfile" {
		t.Errorf("%+v", g)
	}
	// Images DokForge does not run as a database run as they are.
	for image, managed := range map[string]bool{"postgres:16.4-alpine3.20": true, "postgres": true, "pgvector/pgvector:pg17": false, "docker.io/library/postgres:17": true} {
		if _, ok := engineOf(state.EnginePostgres, image); ok != managed {
			t.Errorf("%s: %v", image, ok)
		}
	}
	it = &Item{Name: "Vectors", Kind: KindDatabase}
	it.setDatabase(state.EnginePostgres, "pgvector/pgvector:pg17", workload.Spec{}, nil, map[string]string{"POSTGRES_USER": "a"}, map[string]string{"POSTGRES_PASSWORD": "b"})
	if s := it.Recreate(nil); it.Kind != KindApp || s.Spec.Image != "pgvector/pgvector:pg17" || s.Options.InitialSecrets["POSTGRES_PASSWORD"] != "b" || len(s.Spec.Volumes) != 1 {
		t.Errorf("%+v", s)
	}
}

// What is stopped there, runs on another server, or belongs to Dokploy itself
// is told before anything is made.
func TestWhatDokployDoesBesides(t *testing.T) {
	survey := func(version string) (*Survey, map[string]*Item) {
		t.Helper()
		s, err := Read(context.Background(), Dokploy, old(t, Dokploy, func(m map[string]json.RawMessage) {
			put := func(at, field, value string) {
				if !strings.Contains(string(m[at]), field) {
					t.Fatalf("%s has no %s", at, field)
				}
				m[at] = json.RawMessage(strings.Replace(string(m[at]), field, value, 1))
			}
			m["/api/settings.getDokployVersion"] = json.RawMessage(`"` + version + `"`)
			put("/api/application.one?applicationId=app_image001", `"applicationStatus": "done"`, `"applicationStatus": "idle"`)
			put("/api/compose.one?composeId=cmp_demo0001", `"composeStatus": "done"`, `"composeStatus": "idle"`)
			put("/api/redis.one?redisId=rd_demo0001", `"applicationStatus": "done"`, `"applicationStatus": "done", "serverId": "srv1", "server": {"name": "worker-2", "ipAddress": "203.0.113.9"}`)
			m["/api/schedule.list?id=dokforge&scheduleType=dokploy-server"] = json.RawMessage(`[{"name": "prune", "cronExpression": "0 3 * * *", "command": "docker system prune -f"}, {"name": "unused", "enabled": false}]`)
			m["/api/schedule.list?id=pg_demo0001&scheduleType=postgres"] = json.RawMessage(`[{"name": "vacuum", "cronExpression": "0 4 * * 0", "command": "vacuumdb --all"}]`)
		}).URL, "the-key", nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*Item{}
		for _, it := range s.Projects[0].Environments[0].Items {
			out[it.Service] = it
		}
		return s, out
	}

	s, items := survey("v0.32.2")
	for name, it := range items {
		if want := name == "uptime" || name == "analytics"; it.Stopped != want {
			t.Errorf("%s stopped: %v", name, it.Stopped)
		}
	}
	if n := strings.Join(s.Notes, " "); !strings.Contains(n, "prune") || strings.Contains(n, "unused") {
		t.Errorf("its own schedules: %q", n)
	}
	if n := strings.Join(items["main-db"].Notes, " "); !strings.Contains(n, "vacuumdb --all") || !strings.Contains(n, "0 4 * * 0") {
		t.Errorf("a database's schedule: %q", n)
	}
	s.Seen("198.51.100.1", false)
	for name, it := range items {
		if want := map[bool]string{true: "worker-2"}[name == "cache"]; it.Elsewhere != want {
			t.Errorf("%s is elsewhere: %q", name, it.Elsewhere)
		}
	}
	if items["cache"].OpenAt != "203.0.113.9" {
		t.Errorf("the cache is at %q", items["cache"].OpenAt)
	}

	// DokForge beside one of its other servers.
	s, items = survey("v0.32.2")
	s.Seen("203.0.113.9", false)
	if items["cache"].Elsewhere != "" || items["api"].Elsewhere != "Dokploy's own server" {
		t.Errorf("seen from the other server: %q %q", items["cache"].Elsewhere, items["api"].Elsewhere)
	}

	// The platform's own server, which it lists as another one too.
	s, items = survey("v0.32.2")
	s.Seen("203.0.113.9", true)
	if items["cache"].Elsewhere != "" || items["api"].Elsewhere != "" {
		t.Errorf("one server under two names: %q %q", items["cache"].Elsewhere, items["api"].Elsewhere)
	}

	if _, items = survey("v0.31.13"); strings.Contains(strings.Join(items["main-db"].Notes, " "), "vacuumdb") {
		t.Error("an older one was asked what it does not know")
	}
}

// Coolify says "exited" of what was stopped or never deployed, with its health
// or without. What is unhealthy or unknown may well run.
func TestWhatIsStoppedAtCoolify(t *testing.T) {
	s, err := Read(context.Background(), Coolify, old(t, Coolify, func(m map[string]json.RawMessage) {
		put := func(at, id, status string) {
			var list []map[string]any
			one := json.Unmarshal(m[at], &list) != nil
			if one {
				list = []map[string]any{{}}
				if err := json.Unmarshal(m[at], &list[0]); err != nil {
					t.Fatal(err)
				}
			}
			for _, it := range list {
				if it["uuid"] == id {
					it["status"] = status
				}
			}
			var out any = list
			if one {
				out = list[0]
			}
			m[at], _ = json.Marshal(out)
		}
		put("/api/v1/applications", "appimage00uuid", "exited:unhealthy")
		put("/api/v1/applications", "appnixpk00uuid", "running:unhealthy")
		put("/api/v1/applications", "appdocker0uuid", "degraded:unhealthy")
		put("/api/v1/services", "svcdemo00uuid", "exited")
		put("/api/v1/services/svcdemo00uuid", "svcdemo00uuid", "exited")
		put("/api/v1/databases", "rddemo000uuid", "unknown:unknown:excluded")
	}).URL, "the-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	items := s.Projects[0].Environments[0].Items
	if len(items) != 6 {
		t.Fatalf("%d items", len(items))
	}
	for _, it := range items {
		want := it.Service == "uptime" || it.Service == "plausible"
		if it.Stopped != want || want != strings.Contains(strings.Join(it.Notes, " "), "does not run there") {
			t.Errorf("%s stopped: %v, %q", it.Service, it.Stopped, it.Notes)
		}
	}
}

func TestNewer(t *testing.T) {
	for v, want := range map[string]bool{"v0.32.0": true, "0.32.2": true, "v1.0.0": true, "v0.31.13": false, "canary": false, "": false, "v0": false} {
		if got := newer(v, 0, 32); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}
