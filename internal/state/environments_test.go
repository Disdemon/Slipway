package state

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestResolveVariables(t *testing.T) {
	services := []Service{
		{Project: "shop", Name: "db", Spec: workload.Spec{Env: map[string]string{"USER": "app"}},
			Secrets: map[string]string{"PASSWORD": "s3cret"}},
		{Project: "shop", Name: "web", Spec: workload.Spec{Env: map[string]string{
			"DATABASE_URL": "postgres://${{ db.USER }}:${{db.PASSWORD}}@${{db.DOKFORGE_PRIVATE_HOST}}/shop",
			"SELF":         "${{web.DOKFORGE_SERVICE}} in ${{web.DOKFORGE_ENVIRONMENT}}",
			"CHAIN":        "${{web.SELF}}!",
			"LITERAL":      "${{ not a reference }}",
		}}},
	}
	got, notes, err := resolveVariables("shop/production", services, true)
	if err != nil || len(notes) != 0 {
		t.Fatal(err, notes)
	}
	for k, want := range map[string]string{
		"DATABASE_URL": "postgres://app:s3cret@db.shop.internal/shop",
		"SELF":         "web in production",
		"CHAIN":        "web in production!",
		"LITERAL":      "${{ not a reference }}",
		VarProject:     "shop",
		VarPrivateHost: "web.shop.internal",
		VarEnvironment: "production",
		VarService:     "web",
	} {
		if got["web"][k] != want {
			t.Errorf("web %s = %q, want %q", k, got["web"][k], want)
		}
	}
	if got["db"]["PASSWORD"] != "s3cret" {
		t.Error("db's secret is not among its variables")
	}

	services[1].Spec.Env["BAD"] = "${{cache.URL}} and ${{db.NOPE}}"
	if _, _, err := resolveVariables("shop/production", services, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("strict with a missing service: %v", err)
	}
	got, notes, err = resolveVariables("shop/production", services, false)
	if err != nil || got["web"]["BAD"] != " and " || len(notes) != 2 {
		t.Fatalf("lenient = %q, %q, %v", got["web"]["BAD"], notes, err)
	}
	delete(services[1].Spec.Env, "BAD")

	services[0].Spec.Env["LOOP"] = "${{web.LOOP}}"
	services[1].Spec.Env["LOOP"] = "${{db.LOOP}}"
	if _, _, err := resolveVariables("shop/production", services, true); err == nil || !strings.Contains(err.Error(), "refers back") {
		t.Fatalf("a cycle: %v", err)
	}
}

func TestEnvironments(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	p, err := s.CreateProject(ctx, "shop", t0)
	if err != nil || len(p.Environments) != 1 || p.Environments[0].Name != DefaultEnvironment {
		t.Fatalf("CreateProject = %+v, %v", p, err)
	}

	// Production: db with a secret, web referring to it.
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db", Image: "postgres:17",
		Env:     map[string]string{"POSTGRES_USER": "app"},
		Volumes: []workload.Volume{{Name: "pg", Path: "/var/lib/postgresql/data"}}}, ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	db, _, err := s.SetEnv(ctx, "shop", "", "db", EnvChange{Secrets: map[string]*string{"POSTGRES_PASSWORD": strPtr("s3cret")}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(db.SecretKeys, []string{"POSTGRES_PASSWORD"}) || db.Spec.Env["POSTGRES_PASSWORD"] != "" ||
		db.Workload().Env["POSTGRES_PASSWORD"] != "s3cret" || db.Deploy.Number != 2 {
		t.Fatalf("db = %+v", db)
	}
	if raw, _ := json.Marshal(db); strings.Contains(string(raw), "s3cret") {
		t.Fatalf("the secret is in the API: %s", raw)
	}
	url := "postgres://${{db.POSTGRES_USER}}:${{db.POSTGRES_PASSWORD}}@${{db.DOKFORGE_PRIVATE_HOST}}/shop"
	webSpec := workload.Spec{Name: "web", Image: "acme/web:1", Env: map[string]string{"DATABASE_URL": url, "LEGACY_DB": "shop-db:5432"},
		Ports: []workload.Port{{HostPort: 8080, ContainerPort: 3000}}}
	web, _, err := s.PutService(ctx, "shop", "", webSpec, ServiceOptions{Domains: []Domain{{Host: "shop.com", Port: 3000}}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if web.Spec.Env["DATABASE_URL"] != url || web.Workload().Env["DATABASE_URL"] != "postgres://app:s3cret@db.shop.internal/shop" ||
		web.Workload().Env[VarPublicURL] != "https://shop.com" {
		t.Fatalf("web env = %v", web.Workload().Env)
	}

	// References that do not resolve are refused.
	for _, env := range []string{"${{cache.URL}}", "${{db.NOPE}}"} {
		bad := workload.Spec{Name: "bad", Image: "x", Env: map[string]string{"X": env}}
		if _, _, err := s.PutService(ctx, "shop", "", bad, ServiceOptions{}, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", env, err)
		}
	}
	// A name is a variable or a secret, not both.
	if _, _, err := s.SetEnv(ctx, "shop", "", "db", EnvChange{Secrets: map[string]*string{"POSTGRES_USER": strPtr("x")}}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a secret shadowing a variable: %v", err)
	}
	// Removing db would break web.
	if _, err := s.DeleteService(ctx, "shop", "", "db"); !errors.Is(err, ErrConflict) {
		t.Errorf("delete a service others refer to: %v", err)
	}

	// Changing db's secret deploys web again.
	if _, _, err := s.SetEnv(ctx, "shop", "", "db", EnvChange{Secrets: map[string]*string{"POSTGRES_PASSWORD": strPtr("n3w")}}, t0); err != nil {
		t.Fatal(err)
	}
	web, _ = s.GetService(ctx, "shop", "", "web")
	if web.Workload().Env["DATABASE_URL"] != "postgres://app:n3w@db.shop.internal/shop" || web.Deploy.Number != 2 || web.Deploy.Message != "db changed" {
		t.Fatalf("web after db changed: %v, %+v", web.Workload().Env, web.Deploy)
	}
	// Setting it to the same value changes nothing.
	if _, _, err := s.SetEnv(ctx, "shop", "", "db", EnvChange{Secrets: map[string]*string{"POSTGRES_PASSWORD": strPtr("n3w")}}, t0); err != nil {
		t.Fatal(err)
	}
	if web, _ = s.GetService(ctx, "shop", "", "web"); web.Deploy.Number != 2 {
		t.Fatalf("web deployed again for nothing: %+v", web.Deploy)
	}
	// A variable web refers to moves to the secrets, and back, in one change
	// each; web's reference never breaks, and its value does not change.
	db, _, err = s.SetEnv(ctx, "shop", "", "db", EnvChange{Env: map[string]string{},
		Secrets: map[string]*string{"POSTGRES_USER": strPtr("app")}}, t0)
	if err != nil || !slices.Equal(db.SecretKeys, []string{"POSTGRES_PASSWORD", "POSTGRES_USER"}) || len(db.Spec.Env) != 0 {
		t.Fatalf("move to a secret: %+v, %v", db, err)
	}
	if _, _, err = s.SetEnv(ctx, "shop", "", "db", EnvChange{Env: map[string]string{"POSTGRES_USER": "app"},
		Secrets: map[string]*string{"POSTGRES_USER": nil}}, t0); err != nil {
		t.Fatalf("move back: %v", err)
	}
	if web, _ = s.GetService(ctx, "shop", "", "web"); web.Deploy.Number != 2 {
		t.Fatalf("web deployed for a move: %+v", web.Deploy)
	}

	// Names.
	for name, want := range map[string]error{"Staging": ErrInvalid, "pr-5": ErrInvalid, "production": ErrConflict,
		"a-name-longer-than-twenty": ErrInvalid} {
		if _, err := s.CreateEnvironment(ctx, "shop", name, "", t0); !errors.Is(err, want) {
			t.Errorf("CreateEnvironment(%q) = %v, want %v", name, err, want)
		}
	}
	if _, err := s.CreateEnvironment(ctx, "nope", "staging", "", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("in a missing project: %v", err)
	}
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", "qa", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("copying a missing environment: %v", err)
	}

	// A copy of production: no secrets, domains or host ports.
	cp, err := s.CreateEnvironment(ctx, "shop", "staging", "production", t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(cp.Services) != 2 || len(cp.Build) != 0 || !slices.Equal(cp.Change.Nodes, []string{"n1"}) {
		t.Fatalf("copy = %+v", cp)
	}
	// db's secret, web's domain, and web's reference to the secret.
	if len(cp.Notes) != 3 {
		t.Fatalf("notes = %q", cp.Notes)
	}
	sdb, _ := s.GetService(ctx, "shop", "staging", "db")
	sweb, _ := s.GetService(ctx, "shop", "staging", "web")
	if sdb.WorkloadName() != "shop-staging-db" || sdb.Workload().Volumes[0].Name != "shop-staging-pg" || len(sdb.Secrets) != 0 {
		t.Errorf("staging db = %+v", sdb)
	}
	if sweb.Workload().Env["DATABASE_URL"] != "postgres://app:@db.staging.shop.internal/shop" || len(sweb.Domains) != 0 ||
		len(sweb.Spec.Ports) != 0 || sweb.Label() != "shop/staging/web" || sweb.Deploy.Message != "copied from production" {
		t.Errorf("staging web = %+v, %v", sweb, sweb.Workload().Env)
	}
	// A literal name of production's db points at staging's.
	if sweb.Spec.Env["LEGACY_DB"] != "shop-staging-db:5432" {
		t.Errorf("staging LEGACY_DB = %q", sweb.Spec.Env["LEGACY_DB"])
	}
	// web's reference to db's secret is broken in staging until the secret is
	// set there, but that does not stop other services being saved; one whose
	// own reference is broken still is refused.
	if _, _, err := s.PutService(ctx, "shop", "staging", workload.Spec{Name: "whoami", Image: "traefik/whoami"}, ServiceOptions{}, t0); err != nil {
		t.Errorf("an unrelated service in an environment with a broken reference: %v", err)
	}
	broken := workload.Spec{Name: "worker", Image: "x", Env: map[string]string{"PW": "${{db.POSTGRES_PASSWORD}}"}}
	if _, _, err := s.PutService(ctx, "shop", "staging", broken, ServiceOptions{}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a service whose own reference is broken: %v", err)
	}
	if _, err := s.DeleteService(ctx, "shop", "staging", "whoami"); err != nil {
		t.Errorf("delete a service nobody refers to: %v", err)
	}
	// Setting staging's secret resolves web there, not in production.
	if _, _, err := s.SetEnv(ctx, "shop", "staging", "db", EnvChange{Secrets: map[string]*string{"POSTGRES_PASSWORD": strPtr("stage")}}, t0); err != nil {
		t.Fatal(err)
	}
	sweb, _ = s.GetService(ctx, "shop", "staging", "web")
	web, _ = s.GetService(ctx, "shop", "", "web")
	if sweb.Workload().Env["DATABASE_URL"] != "postgres://app:stage@db.staging.shop.internal/shop" ||
		web.Workload().Env["DATABASE_URL"] != "postgres://app:n3w@db.shop.internal/shop" {
		t.Errorf("staging %q, production %q", sweb.Workload().Env["DATABASE_URL"], web.Workload().Env["DATABASE_URL"])
	}

	// Names Docker sees cannot collide across projects and environments.
	if _, err := s.CreateProject(ctx, "shop-staging", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop-staging", "", workload.Spec{Name: "db", Image: "x"}, ServiceOptions{}, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("a workload name taken: %v", err)
	}
	vol := workload.Spec{Name: "cache", Image: "x", Volumes: []workload.Volume{{Name: "pg", Path: "/data"}}}
	if _, _, err := s.PutService(ctx, "shop-staging", "", vol, ServiceOptions{}, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("a volume name taken: %v", err)
	}

	// Listing.
	shop, _ := getProject(ctx, s.pool, "shop")
	if envs := shop.Environments; len(envs) != 2 || envs[0].Name != "production" || envs[1].Name != "staging" {
		t.Errorf("environments = %+v", envs)
	}
	if all, _ := s.ListServices(ctx, "shop", ""); len(all) != 4 || all[0].Environment != "production" || all[3].Environment != "staging" {
		t.Errorf("all services = %d", len(all))
	}
	if prod, _ := s.ListServices(ctx, "shop", "production"); len(prod) != 2 {
		t.Errorf("production services = %d", len(prod))
	}

	// Removal.
	if _, _, err := s.DeleteEnvironment(ctx, "shop", "production"); !errors.Is(err, ErrInvalid) {
		t.Errorf("remove production: %v", err)
	}
	gone, change, err := s.DeleteEnvironment(ctx, "shop", "staging")
	if err != nil || gone.Name != "staging" || gone.Preview != nil || !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("DeleteEnvironment = %+v, %+v, %v", gone, change, err)
	}
	if _, err := s.GetService(ctx, "shop", "staging", "db"); !errors.Is(err, ErrNotFound) {
		t.Errorf("staging's db is still there: %v", err)
	}
	if _, _, err := s.DeleteEnvironment(ctx, "shop", "staging"); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove it twice: %v", err)
	}
	// Removing the secret web needs is refused; removing web, then db, works.
	if _, _, err := s.SetEnv(ctx, "shop", "", "db", EnvChange{Secrets: map[string]*string{"POSTGRES_PASSWORD": nil}}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("remove a secret web refers to: %v", err)
	}
	if _, err := s.DeleteService(ctx, "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteService(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
}
