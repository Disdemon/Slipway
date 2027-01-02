package compose

import (
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

const app = `
name: shop
x-common: &common
  restart: unless-stopped
  environment:
    LOG_LEVEL: info
services:
  web:
    <<: *common
    build:
      context: ./web
      dockerfile: Dockerfile.prod
      args:
        NODE_ENV: production
    environment:
      DATABASE_URL: postgres://shop:${DB_PASSWORD:-secret}@db:5432/shop
      PRICE: "$$5"
      API: ${{api.URL}}
    env_file: .env.web
    ports:
      - "8080:3000"
    labels:
      - traefik.http.routers.web.rule=Host(` + "`shop.example.com`" + `) || Host(` + "`www.shop.example.com`" + `)
      - traefik.http.services.web.loadbalancer.server.port=3000
    depends_on:
      db:
        condition: service_healthy
    deploy:
      resources:
        limits: {cpus: "0.5", memory: 512M}
        reservations: {cpus: "0.25", memory: 128M}
  db:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: shop
      POSTGRES_DB: shop
      POSTGRES_PASSWORD: ${DB_PASSWORD:-secret}
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD", "pg_isready"]
  cache:
    image: redis:7
  worker_jobs:
    image: ghcr.io/acme/worker:1.2
    command: node worker.js --queue "high prio"
    volumes:
      - uploads:/srv/uploads:ro
      - ./config:/etc/worker
    user: "1000"
  files:
    image: nginx:1.27
    volumes:
      - uploads:/usr/share/nginx/html
  debug:
    image: busybox
    profiles: [debug]
volumes:
  pgdata:
  uploads:
secrets:
  token:
    file: ./token
`

func TestLoadAndTranslate(t *testing.T) {
	f, err := Load([]byte(app), map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "shop" || len(f.Services) != 6 {
		t.Fatalf("file %q with %d services", f.Name, len(f.Services))
	}
	files := map[string]string{"deploy/.env.web": "# web\nexport FEATURE=on\nGREETING=\"hello world\"\n"}
	plans, warnings := Translate(f, Source{Repository: "https://github.com/acme/shop.git", Branch: "main", Dir: "deploy",
		ReadFile: func(name string) ([]byte, error) {
			if c, ok := files[name]; ok {
				return []byte(c), nil
			}
			return nil, errors.New("not found")
		}})
	byName := map[string]Plan{}
	for _, p := range plans {
		byName[p.Name] = p
	}
	if len(plans) != 5 || byName["debug"].Name != "" {
		t.Fatalf("plans %v", slices.Collect(func(yield func(string) bool) {
			for _, p := range plans {
				yield(p.Name)
			}
		}))
	}

	web := byName["web"]
	if web.Git == nil || web.Git.Context != "deploy/web" || web.Git.Dockerfile != "Dockerfile.prod" || web.Git.Branch != "main" || web.Spec.Image != "" {
		t.Errorf("web git %+v image %q", web.Git, web.Spec.Image)
	}
	wantEnv := map[string]string{
		"DATABASE_URL": "postgres://shop:secret@db:5432/shop", "PRICE": "$5", "API": "${{api.URL}}",
		"LOG_LEVEL": "info", "FEATURE": "on", "GREETING": "hello world",
	}
	for k, v := range wantEnv {
		if web.Spec.Env[k] != v {
			t.Errorf("web %s = %q, want %q", k, web.Spec.Env[k], v)
		}
	}
	if len(web.Spec.Ports) != 1 || web.Spec.Ports[0] != (workload.Port{HostPort: 8080, ContainerPort: 3000}) {
		t.Errorf("web ports %+v", web.Spec.Ports)
	}
	if !slices.Equal(web.Domains, []state.Domain{{Host: "shop.example.com", Port: 3000}, {Host: "www.shop.example.com", Port: 3000}}) {
		t.Errorf("web domains %+v", web.Domains)
	}
	if web.Spec.CPUMillis != 500 || web.Spec.MemoryBytes != 512<<20 {
		t.Errorf("web limits %d %d", web.Spec.CPUMillis, web.Spec.MemoryBytes)
	}
	if web.Spec.CPUReserved != 250 || web.Spec.MemoryReserved != 128<<20 {
		t.Errorf("web reserves %d %d", web.Spec.CPUReserved, web.Spec.MemoryReserved)
	}

	if !slices.Equal(web.Spec.WaitFor, []string{"db"}) || web.Spec.Once != nil {
		t.Errorf("web waits for %q, once %v", web.Spec.WaitFor, web.Spec.Once)
	}

	db := byName["db"]
	if db.Database == nil || db.Database.Engine != state.EnginePostgres || db.Database.Version != "16-alpine" ||
		db.Secrets["POSTGRES_PASSWORD"] != "secret" || db.Spec.Env["POSTGRES_USER"] != "shop" ||
		db.Spec.Env["POSTGRES_PASSWORD"] != "" || db.Spec.Image != "" || len(db.Spec.Volumes) != 0 {
		t.Errorf("db %+v %+v", db.Database, db.Spec)
	}

	if cache := byName["cache"]; cache.Database != nil || cache.Spec.Image != "redis:7" {
		t.Errorf("cache %+v", cache)
	}
	worker := byName["worker-jobs"]
	if !slices.Equal(worker.Spec.Command, []string{"node", "worker.js", "--queue", "high prio"}) ||
		!slices.Equal(worker.Spec.Volumes, []workload.Volume{{Name: "uploads", Path: "/srv/uploads", ReadOnly: true}}) || worker.Spec.User == "" {
		t.Errorf("worker %+v", worker.Spec)
	}

	for _, want := range []string{
		"db: healthcheck is not supported",
		"db: is a postgres database DokForge runs and backs up",
		"cache: runs as written, without backups: DokForge's Redis needs a password",
		"worker_jobs: runs as worker-jobs",
		"worker_jobs: volume ./config:/etc/worker is a bind mount",
		"debug: left out: it has profiles (debug)",
	} {
		if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, want) }) {
			t.Errorf("no warning %q in:\n%s", want, strings.Join(warnings, "\n"))
		}
	}
	for _, w := range warnings {
		if strings.Contains(w, "restart") || strings.Contains(w, "DB_PASSWORD") {
			t.Errorf("unexpected warning %q", w)
		}
	}
}

func TestPastedFilesCannotBuild(t *testing.T) {
	f, err := Load([]byte("services:\n  web:\n    build: .\n  api:\n    image: nginx\n    env_file: [api.env]\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{})
	if len(plans) != 1 || plans[0].Name != "api" {
		t.Fatalf("plans %+v", plans)
	}
	if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "web: left out: it is built from source") }) ||
		!slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "api: env_file api.env is not read") }) {
		t.Fatalf("warnings %q", warnings)
	}
}

func TestUpdateOrder(t *testing.T) {
	f, err := Load([]byte(`services:
  bot: {image: bot, deploy: {update_config: {order: stop-first, parallelism: 1}}}
  web: {image: nginx, deploy: {update_config: {order: start-first}}}
  api: {image: nginx}
  db: {image: "postgres:17", environment: {POSTGRES_PASSWORD: pw}, deploy: {update_config: {order: stop-first}}}
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{})
	got := map[string][2]bool{}
	for _, p := range plans {
		got[p.Name] = [2]bool{p.Spec.StopFirst, p.StartFirst}
	}
	if want := map[string][2]bool{"bot": {true, false}, "web": {false, true}, "api": {}, "db": {}}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if all := strings.Join(warnings, "\n"); !strings.Contains(all, "deploy.update_config.parallelism") || strings.Contains(all, "update_config.order") {
		t.Errorf("warnings: %s", all)
	}
	if _, err := Load([]byte("services:\n  bot: {image: bot, deploy: {update_config: {order: last}}}\n"), nil); err == nil {
		t.Error("order: last loaded")
	}
}

func TestReplicas(t *testing.T) {
	f, err := Load([]byte(`services:
  web: {image: nginx, deploy: {replicas: 3}}
  files: {image: nginx, volumes: ["data:/data"], deploy: {replicas: 2}}
  db: {image: "postgres:17", environment: {POSTGRES_PASSWORD: pw}, deploy: {replicas: 2}}
  many: {image: nginx, deploy: {replicas: 50}}
volumes: {data: {}}
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{})
	got := map[string]int{}
	for _, p := range plans {
		got[p.Name] = p.Replicas
	}
	if got["web"] != 3 || got["files"] != 0 || got["db"] != 0 || got["many"] != 20 {
		t.Fatalf("replicas %v", got)
	}
	all := strings.Join(warnings, "\n")
	for _, want := range []string{"files: runs one replica, not 2", "db: runs one replica, not 2", "more than 20"} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings lack %q:\n%s", want, all)
		}
	}
	if _, err := Load([]byte("services:\n  web: {image: nginx, deploy: {replicas: lots}}\n"), nil); err == nil {
		t.Error("replicas: lots loaded")
	}
}

func TestBuildContextStaysInTheRepository(t *testing.T) {
	f, err := Load([]byte("services:\n  web:\n    build: ../../elsewhere\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{Repository: "https://github.com/a/b.git", Branch: "main", Dir: "deploy"})
	if len(plans) != 0 || !strings.Contains(strings.Join(warnings, "\n"), "outside the repository") {
		t.Fatalf("plans %+v warnings %q", plans, warnings)
	}
}

func TestManagedDatabases(t *testing.T) {
	for _, c := range []struct {
		image, env string
		command    []string
		engine     string
		version    string
	}{
		{"postgres", "POSTGRES_PASSWORD=pw", nil, state.EnginePostgres, "17"},
		{"docker.io/library/postgres:16.4-bookworm", "POSTGRES_PASSWORD=pw", nil, state.EnginePostgres, "16.4"},
		{"mysql:8", "MYSQL_ROOT_PASSWORD=pw", nil, state.EngineMySQL, "8"},
		{"redis:7-alpine", "", []string{"redis-server", "--requirepass", "pw"}, state.EngineRedis, "7-alpine"},
		{"postgres:17", "", nil, "", ""},
		{"mariadb:11", "MARIADB_ROOT_PASSWORD=pw", nil, state.EngineMariaDB, "11"},
		{"mariadb:11.4", "MYSQL_ROOT_PASSWORD=pw", nil, state.EngineMariaDB, "11.4"},
		{"mariadb", "", nil, "", ""},
		{"mongo:7", "MONGO_INITDB_ROOT_PASSWORD=pw", nil, state.EngineMongoDB, "7"},
		{"mongo", "", nil, "", ""},
		{"mongo:4.4", "MONGO_INITDB_ROOT_PASSWORD=pw", nil, "", ""}, // older than DokForge runs: as written
		{"bitnami/postgresql:16", "POSTGRESQL_PASSWORD=pw", nil, "", ""},
	} {
		env := map[string]string{}
		if k, v, ok := strings.Cut(c.env, "="); ok {
			env[k] = v
		}
		db, secrets, _ := managedDatabase(Service{Image: c.image, Command: c.command}, env)
		switch {
		case c.engine == "" && db != nil:
			t.Errorf("%s became a %s database", c.image, db.Engine)
		case c.engine != "" && (db == nil || db.Engine != c.engine || db.Version != c.version || len(secrets) == 0):
			t.Errorf("%s: %+v %v", c.image, db, secrets)
		}
	}
}

func TestMariaDBNames(t *testing.T) {
	got := mariadbNames(map[string]string{"MYSQL_USER": "wp", "MYSQL_DATABASE": "wp", "MARIADB_DATABASE": "site", "TZ": "UTC"})
	want := map[string]string{"MARIADB_USER": "wp", "MARIADB_DATABASE": "site", "TZ": "UTC"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInterpolation(t *testing.T) {
	in := interpolator{env: map[string]string{"A": "a", "EMPTY": ""}, missing: map[string]bool{}}
	for _, c := range []struct{ in, want string }{
		{"$A ${A} $${A} $$", "a a ${A} $"},
		{"${EMPTY:-d} ${EMPTY-d} ${UNSET-d} ${UNSET:-${A}}", "d  d a"},
		{"${A:+yes} ${EMPTY:+yes} ${EMPTY+yes}", "yes  yes"},
		{"${{db.URL}} and ${{ db.URL }}", "${{db.URL}} and ${{ db.URL }}"},
		{"cost $5", "cost $5"},
	} {
		got, err := in.expand(c.in)
		if err != nil || got != c.want {
			t.Errorf("%q = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	if _, err := in.expand("${UNSET:?set it}"); err == nil || !strings.Contains(err.Error(), "UNSET set it") {
		t.Errorf("required variable: %v", err)
	}
}

func TestBadFiles(t *testing.T) {
	for _, c := range []string{"", "[]", "services: {}", "services:\n  a: 1\n", "services:\n  a:\n    ports: [\"x\"]\n", "{{{"} {
		if _, err := Load([]byte(c), nil); err == nil {
			t.Errorf("%q loaded", c)
		}
	}
}

func TestParseEnvFile(t *testing.T) {
	got, err := ParseEnvFile([]byte("A=1\n\n# c\nexport B = two words \nC='q #x'\nD=v # comment\r\n"))
	if err != nil || got["A"] != "1" || got["B"] != "two words" || got["C"] != "q #x" || got["D"] != "v" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := ParseEnvFile([]byte("not a line")); err == nil {
		t.Fatal("bad line accepted")
	}
}

// TestInstallTestStack checks the file deploy/test-install.sh deploys.
func TestInstallTestStack(t *testing.T) {
	content, err := os.ReadFile("testdata/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := Load(content, nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{Repository: "https://github.com/Disdemon/DokForge.git", Branch: "main", Dir: "internal/compose/testdata"})
	if len(plans) != 3 {
		t.Fatalf("plans %+v warnings %q", plans, warnings)
	}
	for _, p := range plans {
		switch p.Name {
		case "page":
			if p.Git == nil || p.Git.Context != "internal/build/testdata/site" {
				t.Errorf("page %+v", p.Git)
			}
		case "pg":
			if p.Database == nil || p.Database.Engine != state.EnginePostgres || p.Secrets["POSTGRES_PASSWORD"] != "stack-secret" ||
				p.Spec.Env["POSTGRES_USER"] != "postgres" || p.Spec.Env["POSTGRES_DB"] != "postgres" {
				t.Errorf("pg %+v", p)
			}
		case "kv":
			if p.Database != nil || p.Spec.Image != "redis:7-alpine" {
				t.Errorf("kv %+v", p)
			}
		}
	}
}
