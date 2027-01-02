package manifest

import (
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

const example = `
project = "shop"

[services.web]
build = "./web"
builder = "railpack"
domains = ["shop.example.com", "api.example.com:8080"]
proxied = ["shop.example.com"]
no_cache = ["shop.example.com"]
memory = "512M"
cpus = 0.5
reserve_memory = "128M"
reserve_cpus = 0.25
secrets = ["STRIPE_KEY"]
replicas = 3
pre_deploy = "npm run migrate"
pre_deploy_timeout = "20m"

[services.web.env]
NODE_ENV = "production"
DATABASE_URL = "${{db.DATABASE_URL}}"

[services.web.health]
path = "/healthz"
restart = false
timeout = "90s"

[services.worker]
git = { repository = "https://github.com/acme/worker", branch = "prod", context = "cmd/worker" }
dockerfile = "Dockerfile.worker"
sleep_after = "2h"
command = ["worker", "--queue", "default"]
node = "node-2"

[services.proxy]
image = "nginx:1.27"
ports = ["8080:80", "127.0.0.1:5353:53/udp"]
volumes = ["static:/usr/share/nginx/html:ro", "logs:/var/log/nginx"]

[databases.db]
engine = "postgres"
version = "17"
backup = "daily"
keep = 14

[databases.db.env]
POSTGRES_DB = "shop"

[databases.cache]
engine = "redis"
`

func TestLoadAndTranslate(t *testing.T) {
	f, err := Load([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	if f.Project != "shop" {
		t.Errorf("project = %q", f.Project)
	}
	if got := f.Builds(); !maps.Equal(got, map[string]string{"web": "web"}) {
		t.Errorf("builds = %v", got)
	}

	// Uploaded by dok up.
	plans, warnings := Translate(f, compose.Source{}, map[string]string{"web": strings.Repeat("ab", 32)})
	if len(warnings) > 0 {
		t.Errorf("warnings: %v", warnings)
	}
	byName := map[string]compose.Plan{}
	var names []string
	for _, p := range plans {
		byName[p.Name] = p
		names = append(names, p.Name)
	}
	if want := []string{"cache", "db", "proxy", "web", "worker"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("plans = %v, want %v", names, want)
	}
	web := byName["web"]
	if web.Git == nil || !web.Git.Uploaded() || web.Git.Builder != "railpack" || web.Upload != strings.Repeat("ab", 32) {
		t.Errorf("web source = %+v, upload %q", web.Git, web.Upload)
	}
	if web.Spec.MemoryBytes != 512<<20 || web.Spec.CPUMillis != 500 {
		t.Errorf("web limits = %d bytes, %d millis", web.Spec.MemoryBytes, web.Spec.CPUMillis)
	}
	if web.Spec.MemoryReserved != 128<<20 || web.Spec.CPUReserved != 250 {
		t.Errorf("web reserves %d bytes, %d millis", web.Spec.MemoryReserved, web.Spec.CPUReserved)
	}
	if want := []state.Domain{{Host: "shop.example.com", Proxied: true, NoCache: true}, {Host: "api.example.com", Port: 8080}}; !reflect.DeepEqual(web.Domains, want) {
		t.Errorf("web domains = %v", web.Domains)
	}
	if want := (&workload.PreDeploy{Command: "npm run migrate", TimeoutSeconds: 1200}); !reflect.DeepEqual(web.Spec.PreDeploy, want) {
		t.Errorf("web pre-deploy = %+v", web.Spec.PreDeploy)
	}
	if want := (&workload.HealthCheck{Path: "/healthz", TimeoutSeconds: 90, NoRestart: true}); !reflect.DeepEqual(web.Spec.Health, want) {
		t.Errorf("web health = %+v", web.Spec.Health)
	}
	if !reflect.DeepEqual(web.NeedsSecrets, []string{"STRIPE_KEY"}) || web.Spec.Env["DATABASE_URL"] != "${{db.DATABASE_URL}}" {
		t.Errorf("web secrets %v, env %v", web.NeedsSecrets, web.Spec.Env)
	}
	worker := byName["worker"]
	if want := (&state.GitSource{Repository: "https://github.com/acme/worker", Branch: "prod", Context: "cmd/worker",
		Dockerfile: "Dockerfile.worker"}); !reflect.DeepEqual(worker.Git, want) || worker.Node != "node-2" || worker.SleepAfter == nil || *worker.SleepAfter != 120 || web.SleepAfter != nil {
		t.Errorf("worker = %+v on %q", worker.Git, worker.Node)
	}
	proxy := byName["proxy"]
	if want := []workload.Port{{HostPort: 8080, ContainerPort: 80}, {HostIP: "127.0.0.1", HostPort: 5353, ContainerPort: 53, Protocol: "udp"}}; !reflect.DeepEqual(proxy.Spec.Ports, want) {
		t.Errorf("proxy ports = %+v", proxy.Spec.Ports)
	}
	if want := []workload.Volume{{Name: "static", Path: "/usr/share/nginx/html", ReadOnly: true}, {Name: "logs", Path: "/var/log/nginx"}}; !reflect.DeepEqual(proxy.Spec.Volumes, want) {
		t.Errorf("proxy volumes = %+v", proxy.Spec.Volumes)
	}
	if db := byName["db"]; db.Database == nil || *db.Database != (state.Database{Engine: "postgres", Version: "17", Backup: "daily", Keep: 14}) ||
		db.Spec.Env["POSTGRES_DB"] != "shop" {
		t.Errorf("db = %+v, env %v", db.Database, db.Spec.Env)
	}
	if cache := byName["cache"]; cache.Database == nil || cache.Database.Version == "" {
		t.Errorf("cache = %+v", cache.Database)
	}

	// In a repository: the folder is built from there.
	plans, _ = Translate(f, compose.Source{Repository: "https://github.com/acme/shop.git", Branch: "main", Dir: "deploy"}, nil)
	for _, p := range plans {
		if p.Name == "web" && (p.Git == nil || p.Git.Repository != "https://github.com/acme/shop.git" || p.Git.Context != "deploy/web" || p.Upload != "") {
			t.Errorf("web in a repository = %+v", p.Git)
		}
	}

	// Neither: left out, with the reason.
	plans, warnings = Translate(f, compose.Source{}, nil)
	if len(plans) != 4 || len(warnings) != 1 || !strings.HasPrefix(warnings[0], "web: left out") {
		t.Errorf("without an upload: %d plans, warnings %v", len(plans), warnings)
	}
}

func TestBadFiles(t *testing.T) {
	for _, tc := range []struct{ name, file, want string }{
		{"syntax", "[services.web\nimage = 1", "line 2"},
		{"unknown key", "[services.web]\nimage = \"nginx\"\nimgae = \"x\"", "unknown key services.web.imgae"},
		{"empty", "project = \"shop\"", "no services or databases"},
		{"no source", "[services.web]\ncommand = [\"x\"]", "give it an image"},
		{"two sources", "[services.web]\nimage = \"nginx\"\nbuild = \".\"", "only one of"},
		{"bad name", "[services.Web]\nimage = \"nginx\"", "services.Web"},
		{"clash", "[services.db]\nimage = \"nginx\"\n[databases.db]\nengine = \"postgres\"", "same name"},
		{"outside", "[services.web]\nbuild = \"../web\"", "inside the one"},
		{"engine", "[databases.db]\nengine = \"mongo\"", "not one of"},
		{"port", "[services.web]\nimage = \"nginx\"\nports = [\"80\"]", "host:container"},
		{"volume", "[services.web]\nimage = \"nginx\"\nvolumes = [\"/data\"]", "name:/path"},
		{"memory", "[services.web]\nimage = \"nginx\"\nmemory = \"lots\"", "memory"},
		{"run once with a domain", "[services.web]\nimage = \"nginx\"\nrun_once = true\ndomains = [\"a.example.com\"]", "stops when it is done"},
		{"run once too long", "[services.web]\nimage = \"nginx\"\nrun_once = true\nrun_once_timeout = \"25h\"", "up to 24h"},
		{"run once retries alone", "[services.web]\nimage = \"nginx\"\nrun_once_retries = 2", "go with run_once"},
		{"waits for itself", "[services.web]\nimage = \"nginx\"\nwait_for = [\"web\"]", "cannot wait_for itself"},
		{"pre-deploy timeout alone", "[services.web]\nimage = \"nginx\"\npre_deploy_timeout = \"5m\"", "goes with pre_deploy"},
		{"pre-deploy too long", "[services.web]\nimage = \"nginx\"\npre_deploy = \"x\"\npre_deploy_timeout = \"2h\"", "up to 1h"},
		{"timeout", "[services.web]\nimage = \"nginx\"\n[services.web.health]\ntimeout = \"1.5s\"", "whole seconds"},
		{"secret var", "[services.web]\nimage = \"nginx\"\nsecrets = [\"K\"]\n[services.web.env]\nK = \"v\"", "both a variable and a secret"},
		{"builder", "[services.web]\nbuild = \".\"\nbuilder = \"nix\"", "builder"},
		{"image builder", "[services.web]\nimage = \"nginx\"\nbuilder = \"railpack\"", "not ones that run an image"},
		{"git", "[services.web]\ngit = { repository = \"git@github.com:a/b\" }", "https URL"},
		{"replicas", "[services.web]\nimage = \"nginx\"\nreplicas = 21", "from 1 to 20"},
		{"no_cache", "[services.web]\nimage = \"nginx\"\ndomains = [\"a.example.com\"]\nno_cache = [\"b.example.com\"]", "not one of the service's domains"},
		{"proxied", "[services.web]\nimage = \"nginx\"\ndomains = [\"a.example.com\"]\nproxied = [\"b.example.com\"]", "not one of the service's domains"},
		{"sleep", "[services.web]\nimage = \"nginx\"\nsleep_after = \"90s\"", "whole minutes"},
		{"sleep too soon", "[services.web]\nimage = \"nginx\"\nsleep_after = \"1m\"", "after 5 minutes"},
		{"sleep and replicas", "[services.web]\nimage = \"nginx\"\nreplicas = 2\nsleep_after = \"15m\"", "one replica"},
		{"autoscale and replicas", "[services.web]\nimage = \"nginx\"\nreplicas = 2\nautoscale = { min = 1, max = 3 }", "do not go together"},
		{"autoscale volumes", "[services.web]\nimage = \"nginx\"\nautoscale = { min = 1, max = 3 }\nvolumes = [\"d:/data\"]", "one replica"},
		{"autoscale sleep", "[services.web]\nimage = \"nginx\"\nautoscale = { min = 1, max = 3 }\nsleep_after = \"15m\"", "do not go together"},
		{"autoscale limits", "[services.web]\nimage = \"nginx\"\nautoscale = { min = 3, max = 3 }", "more than the fewest"},
		{"autoscale run once", "[services.web]\nimage = \"nginx\"\nautoscale = { min = 1, max = 3 }\nrun_once = true", "no autoscale"},
		{"replicas volumes", "[services.web]\nimage = \"nginx\"\nreplicas = 2\nvolumes = [\"d:/data\"]", "one replica"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load([]byte(tc.file))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestAutoscaleRoundTrip(t *testing.T) {
	f, err := Load([]byte("[services.web]\nimage = \"nginx\"\nautoscale = { min = 2, max = 6, requests = 600 }\n[services.worker]\nimage = \"nginx\"\nautoscale = { max = 3 }\n[services.other]\nimage = \"nginx\"\nreplicas = 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]*state.Autoscale{"web": {Min: 2, Max: 6, RequestsPerMinute: 600}, "worker": {Min: 1, Max: 3, CPUPercent: 70}, "other": nil}
	plans, _ := Translate(f, compose.Source{}, nil)
	var services []state.Service
	for _, p := range plans {
		if !reflect.DeepEqual(p.Autoscale, want[p.Name]) || p.FixedReplicas != (p.Name == "other") {
			t.Errorf("%s: %+v, fixed %v", p.Name, p.Autoscale, p.FixedReplicas)
		}
		// The replicas it has just now, and when it slept before, stay out.
		services = append(services, state.Service{Name: p.Name, Spec: p.Spec, Replicas: 4, Autoscale: p.Autoscale, SleepAfter: 15})
	}
	out := string(ExportServices(services[1:]))
	if !strings.Contains(out, "autoscale = { min = 2, max = 6, requests = 600 }\n") || !strings.Contains(out, "autoscale = { min = 1, max = 3, cpu = 70 }\n") {
		t.Errorf("export:\n%s", out)
	}
	if _, err := Load([]byte("project = \"shop\"\n" + out)); err != nil {
		t.Errorf("read again: %v\n%s", err, out)
	}
}

func TestExportRoundTrip(t *testing.T) {
	f, err := Load([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	plans, _ := Translate(f, compose.Source{}, map[string]string{"web": strings.Repeat("ab", 32)})
	// As the services are stored: databases have their default variables
	// and image, built services their built image, and secrets their names.
	var services []state.Service
	for _, p := range plans {
		s := state.Service{Name: p.Name, Spec: p.Spec, Git: p.Git, Database: p.Database, Domains: p.Domains, PinnedNode: p.Node,
			SecretKeys: p.NeedsSecrets, Replicas: max(p.Replicas, 1)}
		if p.SleepAfter != nil {
			s.SleepAfter = *p.SleepAfter
		}
		if p.Git != nil {
			s.Spec.Image = "registry.dokforge.internal/shop/" + p.Name + ":1"
		}
		if p.Database != nil {
			env := p.Database.DefaultEnv(p.Name)
			maps.Copy(env, p.Spec.Env)
			s.Spec.Env, s.Spec.Image = env, p.Database.Image()
		}
		services = append(services, s)
	}
	out := Export("shop", "", services)
	for _, want := range []string{"project = \"shop\"", "[services.web]\n# Uploaded", "[databases.db.env]\nPOSTGRES_DB = \"shop\"\n",
		"secrets = [\"STRIPE_KEY\"]", "proxied = [\"shop.example.com\"]", "no_cache = [\"shop.example.com\"]", "timeout = \"90s\"", "replicas = 3\n", "sleep_after = \"120m\"\n", "pre_deploy = \"npm run migrate\"\npre_deploy_timeout = \"1200s\"\n", "\"127.0.0.1:5353:53/udp\""} {
		if !strings.Contains(string(out), want) {
			t.Errorf("export lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "DATABASE_URL = \"postgresql") || strings.Contains(string(out), "registry.dokforge.internal") {
		t.Errorf("export has defaults or built images:\n%s", out)
	}
	g, err := Load(out)
	if err != nil {
		t.Fatalf("load the export: %v\n%s", err, out)
	}
	if g.Services["web"].Build != "web" {
		t.Errorf("an uploaded service exports as build = %q, not its own folder", g.Services["web"].Build)
	}
	again, _ := Translate(g, compose.Source{}, map[string]string{"web": strings.Repeat("ab", 32)})
	for i := range plans {
		if !reflect.DeepEqual(plans[i], again[i]) {
			t.Errorf("%s changed in the round trip:\n%+v\n%+v", plans[i].Name, plans[i], again[i])
		}
	}
}

func TestMemory(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "512M": 512 << 20, "1.5g": 3 << 29, "64Mi": 64 << 20, "2GB": 2 << 30, "1024": 1024, "10k": 10 << 10} {
		got, err := ParseMemory(in)
		if err != nil || got != want {
			t.Errorf("ParseMemory(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for in, want := range map[int64]string{512 << 20: "512M", 3 << 29: "1536M", 2 << 30: "2G", 1000: "1000"} {
		if got := FormatMemory(in); got != want {
			t.Errorf("FormatMemory(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestQuote(t *testing.T) {
	s := "a \"b\" \\ c\n\td\x01 é"
	f, err := Load([]byte("[services.web]\nimage = \"x\"\n[services.web.env]\nK = " + quote(s)))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Services["web"].Env["K"]; got != s {
		t.Errorf("round trip = %q, want %q", got, s)
	}
}

func TestBuildVariablesInTheFile(t *testing.T) {
	f, err := Load([]byte(`
[services.web]
git = { repository = "https://github.com/acme/web" }
secrets = ["NPM_TOKEN"]
build_env = ["PUBLIC_URL"]
build_only = ["NPM_TOKEN"]

[services.web.env]
PUBLIC_URL = "https://example.com"

[services.api]
build = "."
`))
	if err != nil {
		t.Fatal(err)
	}
	plans, _ := Translate(f, compose.Source{Repository: "https://github.com/acme/web.git", Branch: "main"}, nil)
	want := map[string]state.BuildScope{"PUBLIC_URL": state.ScopeBuild, "NPM_TOKEN": state.ScopeBuildOnly}
	if !maps.Equal(plans[1].BuildVars, want) || plans[0].BuildVars != nil {
		t.Fatalf("build vars %v and %v", plans[1].BuildVars, plans[0].BuildVars)
	}
	web := state.Service{Name: "web", Spec: plans[1].Spec, Git: plans[1].Git, BuildVars: plans[1].BuildVars, SecretKeys: []string{"NPM_TOKEN"}}
	out := string(Export("shop", "", []state.Service{web}))
	for _, line := range []string{`build_env = ["PUBLIC_URL"]`, `build_only = ["NPM_TOKEN"]`} {
		if !strings.Contains(out, line) {
			t.Errorf("export lacks %s:\n%s", line, out)
		}
	}
	for _, bad := range []string{
		"[services.a]\nimage = \"nginx\"\nbuild_env = [\"A\"]",
		"[services.a]\nbuild = \".\"\nbuild_env = [\"A\"]\nbuild_only = [\"A\"]",
		"[services.a]\nbuild = \".\"\nbuild_only = [\"A-B\"]",
	} {
		if _, err := Load([]byte(bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestWaitForCIInTheFile(t *testing.T) {
	f, err := Load([]byte(`
[services.web]
git = { repository = "https://github.com/acme/web" }
wait_for_ci = true
ci_timeout = "30m"
ci_min_wait = "5m"

[services.api]
build = "."
`))
	if err != nil {
		t.Fatal(err)
	}
	plans, _ := Translate(f, compose.Source{Repository: "https://github.com/acme/web.git", Branch: "main"}, nil)
	api, web := plans[0], plans[1]
	if !web.Git.Waits() || web.Git.CITimeout() != 30*time.Minute || web.Git.CIMinWait() != 5*time.Minute {
		t.Fatalf("web: %+v", web.Git)
	}
	// Saying nothing leaves the gate as it is set elsewhere.
	if api.Git.WaitForCI != nil {
		t.Fatalf("api: %+v", api.Git)
	}
	out := string(Export("shop", "", []state.Service{{Name: "web", Spec: web.Spec, Git: web.Git}}))
	for _, line := range []string{"wait_for_ci = true", `ci_timeout = "30m"`, `ci_min_wait = "5m"`} {
		if !strings.Contains(out, line) {
			t.Errorf("export lacks %s:\n%s", line, out)
		}
	}
	if _, err := Load([]byte(out)); err != nil {
		t.Errorf("the export does not load: %v", err)
	}
	for _, bad := range []string{
		"[services.a]\nimage = \"nginx\"\nwait_for_ci = true",
		"[services.a]\nbuild = \".\"\nci_timeout = \"5s\"",
		"[services.a]\nbuild = \".\"\nci_timeout = \"48h\"",
		"[services.a]\nbuild = \".\"\nci_timeout = \"soon\"",
		"[services.a]\nbuild = \".\"\nci_min_wait = \"1s\"",
	} {
		if _, err := Load([]byte(bad)); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}
