package eject

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func services() []state.Service {
	pg := &state.Database{Engine: state.EnginePostgres, Version: "17", Backup: state.BackupDaily, Keep: 3}
	pgEnv := pg.DefaultEnv("db")
	redis := &state.Database{Engine: state.EngineRedis, Version: "7.4"}
	return []state.Service{
		{Project: "shop", Name: "web", Domains: []state.Domain{{Host: "shop.example.com", Port: 3000}},
			Git:   &state.GitSource{Repository: "https://github.com/acme/shop.git", Branch: "main", Context: "web", Dockerfile: "Dockerfile", Builder: "dockerfile"},
			Build: state.BuildSummary{Commit: "0123456789abcdef0123456789abcdef01234567"},
			Spec: workload.Spec{Name: "web", Image: "registry.dokforge.internal/shop/web:b3", MemoryBytes: 512 << 20, CPUMillis: 500,
				Env: map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}", "PRICE": "$5", "CACHE": "${{cache.REDIS_URL}}",
					"SELF": "${{web.DOKFORGE_PUBLIC_URL}}"},
				Health: &workload.HealthCheck{Path: "/healthz"}},
			SecretKeys: []string{"STRIPE_KEY"}, Secrets: map[string]string{"STRIPE_KEY": "sk_live_'x"}},
		{Project: "shop", Name: "db", Database: pg,
			Spec: workload.Spec{Name: "db", Image: pg.Image(), Env: pgEnv,
				Volumes: []workload.Volume{{Name: state.DatabaseVolume, Path: pg.DataPath()}}},
			SecretKeys: []string{"POSTGRES_PASSWORD"}, Secrets: map[string]string{"POSTGRES_PASSWORD": "pw1"}},
		{Project: "shop", Name: "cache", Database: redis,
			Spec: workload.Spec{Name: "cache", Image: redis.Image(), Env: redis.DefaultEnv("cache"),
				Command: []string{"sh", "-c", `exec redis-server --requirepass "$REDIS_PASSWORD"`},
				Volumes: []workload.Volume{{Name: state.DatabaseVolume, Path: redis.DataPath()}}},
			SecretKeys: []string{"REDIS_PASSWORD"}, Secrets: map[string]string{"REDIS_PASSWORD": "pw2"}},
		{Project: "shop", Name: "api", Git: &state.GitSource{Repository: state.UploadRepository, Dockerfile: "Dockerfile"},
			Spec: workload.Spec{Name: "api", Image: "registry.dokforge.internal/shop/api:b1"}},
		{Project: "shop", Name: "adminer", Spec: workload.Spec{Name: "adminer", Image: "adminer:4",
			Ports:   []workload.Port{{HostIP: "127.0.0.1", HostPort: 8081, ContainerPort: 8080}},
			Volumes: []workload.Volume{{Name: "sessions", Path: "/sessions", ReadOnly: true}}}},
	}
}

func TestEject(t *testing.T) {
	out, err := Eject(Input{Project: "shop", Services: services()})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".env", "Caddyfile", "README.md", "backup/backup.sh", "backup/restore.sh", "docker-compose.yml"}; !slices.Equal(slices.Sorted(maps.Keys(out.Files)), want) {
		t.Fatalf("files %v", slices.Sorted(maps.Keys(out.Files)))
	}
	cf := out.Files["docker-compose.yml"]

	// Without --with-secrets, the secrets are named and empty.
	env, err := compose.ParseEnvFile([]byte(out.Files[".env"]))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"WEB_STRIPE_KEY": "", "DB_POSTGRES_PASSWORD": "", "CACHE_REDIS_PASSWORD": ""}; !maps.Equal(env, want) {
		t.Fatalf(".env = %v", env)
	}

	// Compose reads the file; with the secrets filled in, the references
	// come out as DokForge resolved them.
	f, err := compose.Load([]byte(cf), map[string]string{"WEB_STRIPE_KEY": "sk", "DB_POSTGRES_PASSWORD": "pw1", "CACHE_REDIS_PASSWORD": "pw2"})
	if err != nil {
		t.Fatalf("load: %v\n%s", err, cf)
	}
	byName := map[string]compose.Service{}
	for _, s := range f.Services {
		byName[s.Name] = s
	}
	if want := []string{"adminer", "api", "cache", "caddy", "db", "web"}; !slices.Equal(slices.Sorted(maps.Keys(byName)), want) {
		t.Fatalf("services %v", slices.Sorted(maps.Keys(byName)))
	}
	web := byName["web"]
	for k, want := range map[string]string{
		"DATABASE_URL":        "postgresql://app:pw1@db:5432/app",
		"CACHE":               "redis://default:pw2@cache:6379",
		"PRICE":               "$5",
		"STRIPE_KEY":          "sk",
		"SELF":                "https://shop.example.com",
		"DOKFORGE_PUBLIC_URL": "https://shop.example.com",
	} {
		if got := web.Environment[k]; got != want {
			t.Errorf("web %s = %q, want %q", k, got, want)
		}
	}
	if web.Build == nil || web.Build.Context != "https://github.com/acme/shop.git#0123456789abcdef0123456789abcdef01234567:web" ||
		web.MemoryBytes != 512<<20 || web.CPUMillis != 500 {
		t.Errorf("web %+v %+v", web, web.Build)
	}
	if cache := byName["cache"]; !slices.Equal(cache.Command, []string{"sh", "-c", `exec redis-server --requirepass "$REDIS_PASSWORD"`}) ||
		cache.Environment["REDIS_PASSWORD"] != "pw2" {
		t.Errorf("cache %q %v", cache.Command, cache.Environment)
	}
	if db := byName["db"]; db.Image != "postgres:17" || len(db.Volumes) != 1 || db.Volumes[0].Source != "db-data" {
		t.Errorf("db %+v", db)
	}
	if api := byName["api"]; api.Build == nil || api.Build.Context != "./api" {
		t.Errorf("api %+v", api.Build)
	}
	for _, want := range []string{"\"127.0.0.1:8081:8080\"", "sessions:/sessions:ro", "- db.shop.internal", "- shop-db",
		"# Built from source uploaded with dok up: put it in ./api."} {
		if !strings.Contains(cf, want) && !strings.Contains(cf, strings.Trim(want, `"`)) {
			t.Errorf("compose file lacks %q:\n%s", want, cf)
		}
	}
	if !strings.Contains(out.Files["Caddyfile"], "shop.example.com {\n\treverse_proxy web:3000\n}") {
		t.Errorf("Caddyfile:\n%s", out.Files["Caddyfile"])
	}
	backup := out.Files["backup/backup.sh"]
	if !strings.Contains(backup, "dump db 3 dump 'export PGPASSWORD=") || !strings.Contains(backup, "dump cache 7 rdb ") {
		t.Errorf("backup.sh:\n%s", backup)
	}
	restore := out.Files["backup/restore.sh"]
	if !strings.Contains(restore, "docker compose cp \"$file\" db:/tmp/dokforge-restore.dump") ||
		!strings.Contains(restore, "docker compose cp \"$file\" cache:/data/dokforge-restore.rdb\n  docker compose restart cache") {
		t.Errorf("restore.sh:\n%s", restore)
	}
	if !strings.Contains(out.Files["README.md"], "0 3 * * * cd /path/to/this/folder && ./backup/backup.sh db") {
		t.Errorf("README:\n%s", out.Files["README.md"])
	}
	for _, want := range []string{"api: put the source dok up uploaded in ./api", "web: its health check (GET /healthz) is not ejected; deploys are no longer health-gated"} {
		if !slices.Contains(out.Notes, want) {
			t.Errorf("notes %q lack %q", out.Notes, want)
		}
	}
}

func TestEjectWithSecrets(t *testing.T) {
	out, err := Eject(Input{Project: "shop", Environment: "staging", Services: services(), WithSecrets: true})
	if err != nil {
		t.Fatal(err)
	}
	env, err := compose.ParseEnvFile([]byte(out.Files[".env"]))
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"WEB_STRIPE_KEY": "sk_live_'x", "DB_POSTGRES_PASSWORD": "pw1", "CACHE_REDIS_PASSWORD": "pw2"}; !maps.Equal(env, want) {
		t.Fatalf(".env = %v\n%s", env, out.Files[".env"])
	}
	if !strings.HasPrefix(out.Files["docker-compose.yml"], "# The staging environment of shop") ||
		!strings.Contains(out.Files["docker-compose.yml"], "name: shop-staging\n") {
		t.Errorf("compose file:\n%s", out.Files["docker-compose.yml"])
	}
}

func TestEjectSharedVariables(t *testing.T) {
	in := Input{Project: "shop", WithSecrets: true,
		Services: []state.Service{{Project: "shop", Name: "web", Spec: workload.Spec{Name: "web", Image: "web:1",
			Env: map[string]string{"REGION": "${{shared.REGION}}", "KEY": "${{shared.KEY}}"}}}},
		Shared: state.Service{Name: state.SharedName, Spec: workload.Spec{Env: map[string]string{"REGION": "eu"}},
			SecretKeys: []string{"KEY"}, Secrets: map[string]string{"KEY": "k1"}}}
	out, err := Eject(in)
	if err != nil {
		t.Fatal(err)
	}
	cf := out.Files["docker-compose.yml"]
	if !strings.Contains(cf, "REGION: eu") || !strings.Contains(cf, "KEY: ${SHARED_KEY}") || !strings.Contains(out.Files[".env"], "SHARED_KEY='k1'") || strings.Contains(cf, "shared:") {
		t.Fatalf("%s\n%s", cf, out.Files[".env"])
	}
}

func TestEjectWithoutDatabasesOrDomains(t *testing.T) {
	out, err := Eject(Input{Project: "tools", Services: []state.Service{{Project: "tools", Name: "web", Spec: workload.Spec{Name: "web", Image: "nginx"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".env", "README.md", "docker-compose.yml"}; !slices.Equal(slices.Sorted(maps.Keys(out.Files)), want) {
		t.Fatalf("files %v", slices.Sorted(maps.Keys(out.Files)))
	}
}
