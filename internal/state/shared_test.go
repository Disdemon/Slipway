package state

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestSharedVariables(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	put := func(name string, env map[string]string) error {
		_, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "acme/" + name + ":1", Env: env}, ServiceOptions{}, t0)
		return err
	}
	set := func(ch EnvChange) (SharedVariables, error) {
		out, _, err := s.SetShared(ctx, "shop", "", ch, t0)
		return out, err
	}
	get := func(env, name string) Service {
		t.Helper()
		svc, err := s.GetService(ctx, "shop", env, name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if v, err := s.GetShared(ctx, "shop", ""); err != nil || v.Env == nil || v.SecretKeys == nil || len(v.UsedBy) != 0 {
		t.Fatalf("none: %+v, %v", v, err)
	}
	if _, err := s.GetShared(ctx, "shop", "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such environment: %v", err)
	}
	if err := put("web", map[string]string{"KEY": "${{shared.API_KEY}}"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no shared variable API_KEY") {
		t.Errorf("a shared variable that is not there: %v", err)
	}

	if err := put("db", map[string]string{"PASS": "p"}); err != nil {
		t.Fatal(err)
	}
	if _, err := set(EnvChange{Env: map[string]string{"REGION": "eu", "DB": "db://${{db.PASS}}"}, Secrets: map[string]*string{"API_KEY": strPtr("shared secret")}}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := s.pool.QueryRow(ctx, "SELECT shared_secrets::text FROM environments WHERE shared_secrets IS NOT NULL").Scan(&raw); err != nil || strings.Contains(raw, "shared secret") {
		t.Errorf("the secret is stored as %s, %v", raw, err)
	}
	if err := put("web", map[string]string{"KEY": "${{shared.API_KEY}}", "DB": "${{ shared.DB }}"}); err != nil {
		t.Fatal(err)
	}
	if err := put("other", nil); err != nil {
		t.Fatal(err)
	}
	if env := get("", "web").Workload().Env; env["KEY"] != "shared secret" || env["DB"] != "db://p" || env["REGION"] != "" {
		t.Fatalf("web gets %v", env)
	}

	// A new value deploys those that use it, and only them.
	v, err := set(EnvChange{Secrets: map[string]*string{"API_KEY": strPtr("k2")}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.SecretKeys, []string{"API_KEY"}) || v.Env["REGION"] != "eu" || !slices.Equal(v.UsedBy["API_KEY"], []string{"web"}) || len(v.UsedBy["REGION"]) != 0 {
		t.Errorf("%+v", v)
	}
	if web := get("", "web"); web.Workload().Env["KEY"] != "k2" || web.Deploy.Number != 2 || web.Deploy.Message != "shared variables changed" {
		t.Errorf("web after: %v %+v", web.Workload().Env, web.Deploy)
	}
	if n := get("", "other").Deploy.Number; n != 1 {
		t.Errorf("other was deployed again: #%d", n)
	}
	// So does what a shared variable refers to.
	if err := put("db", map[string]string{"PASS": "q"}); err != nil {
		t.Fatal(err)
	}
	if env := get("", "web").Workload().Env; env["DB"] != "db://q" {
		t.Errorf("web gets %v", env)
	}

	for what, ch := range map[string]EnvChange{
		"one that is used":       {Secrets: map[string]*string{"API_KEY": nil}},
		"used, by a plain set":   {Env: map[string]string{"REGION": "eu"}},
		"a bad name":             {Env: map[string]string{"DB": "x", "a-b": "x"}},
		"DokForge's name":        {Env: map[string]string{"DB": "x", "DOKFORGE_X": "x"}},
		"plain and secret":       {Env: map[string]string{"DB": "x", "API_KEY": "x"}},
		"refers to itself":       {Env: map[string]string{"DB": "${{shared.DB}}"}},
		"refers to what is gone": {Env: map[string]string{"DB": "${{db.NOPE}}"}},
	} {
		if _, err := set(ch); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := s.DeleteService(ctx, "shop", "", "db"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "the shared variables") {
		t.Errorf("deleting what a shared variable refers to: %v", err)
	}
	if err := put("shared", nil); !errors.Is(err, ErrConflict) {
		t.Errorf("a service named shared: %v", err)
	}

	// A copy has the plain ones; secrets are to be set again, and stay.
	cp, err := s.CreateEnvironment(ctx, "shop", "staging", DefaultEnvironment, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(cp.Notes, func(n string) bool { return strings.Contains(n, "the shared secrets (API_KEY) are not copied") }) {
		t.Errorf("notes %q", cp.Notes)
	}
	if env := get("staging", "web").Workload().Env; env["DB"] != "db://q" || env["KEY"] != "" {
		t.Errorf("the copy gets %v", env)
	}
	if _, _, err := s.SetShared(ctx, "shop", "staging", EnvChange{Secrets: map[string]*string{"API_KEY": strPtr("staging")}}, t0); err != nil {
		t.Fatal(err)
	}
	if a, b := get("staging", "web").Workload().Env["KEY"], get("", "web").Workload().Env["KEY"]; a != "staging" || b != "k2" {
		t.Errorf("staging has %s, production %s", a, b)
	}

	// An environment with a service of that name keeps it.
	if _, err := s.CreateEnvironment(ctx, "shop", "old", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "old", workload.Spec{Name: "shared", Image: "x"}, ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetShared(ctx, "shop", "old", EnvChange{Env: map[string]string{"A": "b"}}, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("shared variables next to a service named shared: %v", err)
	}
}

func TestSharedVariablesInBuilds(t *testing.T) {
	shared := Service{Name: SharedName, shared: true, Spec: workload.Spec{Env: map[string]string{"REGION": "eu"}}, Secrets: map[string]string{"TOKEN": "s3cret"}}
	web := Service{Name: "web", Spec: workload.Spec{Env: map[string]string{"T": "${{shared.TOKEN}}", "R": "${{shared.REGION}}"}},
		BuildVars: map[string]BuildScope{"T": ScopeBuild, "R": ScopeBuild}, Resolved: map[string]string{"T": "s3cret", "R": "eu"}}
	vars, _ := BuildInputs(web, []Service{web, shared})
	if len(vars) != 2 || vars[0].Name != "R" || vars[0].Secret || !vars[1].Secret {
		t.Errorf("%+v", vars)
	}
	if mask := referencedSecrets(web, []Service{web, shared}); !slices.Contains(mask, "s3cret") {
		t.Errorf("the log would show the secret: %q", mask)
	}
}

func TestDuplicateService(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres"}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "acme/web:1",
		Env:     map[string]string{"DB": "${{db.DATABASE_URL}}", "ME": "http://${{web.DOKFORGE_PRIVATE_HOST}}:80", "HOST": "web.shop.internal"},
		Volumes: []workload.Volume{{Name: "uploads", Path: "/data"}}, Ports: []workload.Port{{HostPort: 8080, ContainerPort: 80}},
	}, ServiceOptions{Domains: []Domain{{Host: "shop.com", Port: 80}}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetEnv(ctx, "shop", "", "web", EnvChange{Secrets: map[string]*string{"KEY": strPtr("s")}}, t0); err != nil {
		t.Fatal(err)
	}
	out, err := s.DuplicateService(ctx, "shop", "", "web", "web2", t0)
	if err != nil {
		t.Fatal(err)
	}
	c, src := out.Service, func() Service { v, _ := s.GetService(ctx, "shop", "", "web"); return v }()
	env := c.Workload().Env
	if c.Name != "web2" || c.Spec.Image != "acme/web:1" || c.Deploy.Number != 1 || c.Deploy.Message != "copied from web" || len(c.Domains) != 0 || len(c.Spec.Ports) != 0 ||
		c.Spec.Volumes[0].Name != "web2-uploads" || src.Spec.Volumes[0].Name != "uploads" {
		t.Errorf("%+v", c)
	}
	if env["KEY"] != "s" || env["DB"] != src.Workload().Env["DB"] || env["DB"] == "" || env["ME"] != "http://web2.shop.internal:80" || env["HOST"] != "web2.shop.internal" {
		t.Errorf("env %v", env)
	}
	if len(out.Notes) != 3 {
		t.Errorf("notes %q", out.Notes)
	}
	if src.Deploy.Number != 2 {
		t.Errorf("the service copied was deployed again: %+v", src.Deploy)
	}

	d, err := s.DuplicateService(ctx, "shop", "", "db", "db2", t0)
	if err != nil {
		t.Fatal(err)
	}
	db, _ := s.GetService(ctx, "shop", "", "db")
	if d.Service.Database == nil || d.Service.Secrets["POSTGRES_PASSWORD"] == "" || d.Service.Secrets["POSTGRES_PASSWORD"] == db.Secrets["POSTGRES_PASSWORD"] ||
		d.Service.Spec.Volumes[0].Name == db.Spec.Volumes[0].Name {
		t.Errorf("%+v", d.Service)
	}

	for name, want := range map[string]error{"web": ErrConflict, "Bad Name": ErrInvalid, "": ErrInvalid} {
		if _, err := s.DuplicateService(ctx, "shop", "", "web", name, t0); !errors.Is(err, want) {
			t.Errorf("%q: %v", name, err)
		}
	}
	if _, err := s.DuplicateService(ctx, "shop", "", "nope", "x", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("nothing to copy: %v", err)
	}
}
