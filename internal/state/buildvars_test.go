package state

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/workload"
)

// deployed makes a git service of web, with a database it refers to, and
// finishes its first build.
func deployedWithDB(t *testing.T, s *PostgresStore) Service {
	t.Helper()
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	put(t, s, "default", workload.Spec{Name: "db", Image: "redis:7", Env: map[string]string{"HOST": "db-1"}}, "")
	if _, _, err := s.SetEnv(ctx, "default", "", "db", EnvChange{Secrets: map[string]*string{"PASSWORD": strPtr("p4ssword")}}, t0); err != nil {
		t.Fatal(err)
	}
	svc, err := putGit(t, s, workload.Spec{Name: "web", Env: map[string]string{
		"API_URL": "https://api", "DB_HOST": "${{db.HOST}}", "LOG": "info",
		"DB_URL": "redis://:${{db.PASSWORD}}@${{db.HOST}}",
	}}, GitSource{Repository: "https://github.com/acme/web"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: sha1, Trigger: TriggerChange}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 1)
	return svc
}

func finishBuild(t *testing.T, s *PostgresStore, number int) {
	t.Helper()
	out, err := s.UpdateBuild(ctx, "n1", "default-web", number, BuildUpdate{Status: BuildSucceeded}, t0)
	if err != nil || !out.Settled || len(out.Change.Rebuilt) != 0 {
		t.Fatalf("finish build %d: %+v %v", number, out, err)
	}
	if _, err := s.FinishDeploy(ctx, out.Service.ID, out.Build.Deploy, DeploySucceeded, "", t0); err != nil {
		t.Fatal(err)
	}
}

func rebuilt(c Change) []string {
	var out []string
	for _, s := range c.Rebuilt {
		out = append(out, s.Name)
	}
	return out
}

func TestBuildVariables(t *testing.T) {
	s := openStore(t)
	deployedWithDB(t, s)

	// Marking variables builds the last commit again. One that only builds
	// get leaves the running container.
	web, change, err := s.SetEnv(ctx, "default", "", "web", EnvChange{
		Secrets: map[string]*string{"NPM_TOKEN": strPtr("npm_123456")},
		Scopes:  map[string]BuildScope{"NPM_TOKEN": ScopeBuildOnly, "API_URL": ScopeBuild, "DB_URL": ScopeBuild},
	}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rebuilt(change), []string{"web"}) || web.Build.Number != 2 || web.Build.Commit != sha1 {
		t.Fatalf("rebuild: %v %+v", rebuilt(change), web.Build)
	}
	env := web.Workload().Env
	if _, ok := env["NPM_TOKEN"]; ok || env["API_URL"] != "https://api" {
		t.Fatalf("runtime env %v", env)
	}
	jobs, err := s.ActiveBuilds(ctx, "n1")
	if err != nil || len(jobs) != 1 || !jobs[0].Variables {
		t.Fatalf("jobs %+v %v", jobs, err)
	}

	// The builder gets them: secrets, and what refers to one, as secrets.
	got, err := s.BuildValues(ctx, "n1", "default-web", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []BuildVariable{
		{Name: "API_URL", Value: "https://api"},
		{Name: "DB_URL", Value: "redis://:p4ssword@db-1", Secret: true},
		{Name: "NPM_TOKEN", Value: "npm_123456", Secret: true},
	}
	if !slices.Equal(got.Variables, want) || len(got.Missing) != 0 || len(got.VariablesKey) != 32 || len(got.SecretsKey) != 32 {
		t.Fatalf("values %+v", got)
	}
	if strings.Contains(got.VariablesKey+got.SecretsKey, "npm") {
		t.Fatal("a key shows a value")
	}
	if _, err := s.BuildValues(ctx, "n2", "default-web", 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("values for another node: %v", err)
	}
	finishBuild(t, s, 2)

	// A new value of a secret builds again, and changes both keys, but
	// does not restart the container by itself.
	before, _ := s.GetService(ctx, "default", "", "web")
	after, change, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Secrets: map[string]*string{"NPM_TOKEN": strPtr("npm_654321")}}, t0)
	if err != nil || !slices.Equal(rebuilt(change), []string{"web"}) || after.Deploy.Number != before.Deploy.Number {
		t.Fatalf("new secret: %v %v deploy %d→%d", rebuilt(change), err, before.Deploy.Number, after.Deploy.Number)
	}
	next, err := s.BuildValues(ctx, "n1", "default-web", 3)
	if err != nil || next.SecretsKey == got.SecretsKey || next.VariablesKey == got.VariablesKey {
		t.Fatalf("keys %+v %v", next, err)
	}
	finishBuild(t, s, 3)

	// A variable only the container gets does not build.
	env = map[string]string{}
	for k, v := range after.Spec.Env {
		env[k] = v
	}
	env["LOG"] = "debug"
	_, change, err = s.SetEnv(ctx, "default", "", "web", EnvChange{Env: env}, t0)
	if err != nil || len(change.Rebuilt) != 0 {
		t.Fatalf("runtime variable built: %v %v", rebuilt(change), err)
	}

	// Nor does taking a variable out of the container only.
	_, change, err = s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{"API_URL": ScopeBuildOnly}}, t0)
	if err != nil || len(change.Rebuilt) != 0 {
		t.Fatalf("narrowing the scope built: %v %v", rebuilt(change), err)
	}

	// A change to a service a build variable refers to builds too.
	_, change, err = s.SetEnv(ctx, "default", "", "db", EnvChange{Secrets: map[string]*string{"PASSWORD": strPtr("n3wpassword")}}, t0)
	if err != nil || !slices.Equal(rebuilt(change), []string{"web"}) {
		t.Fatalf("referenced secret: %v %v", rebuilt(change), err)
	}
	finishBuild(t, s, 4)

	// Removing a variable removes its scope.
	web, change, err = s.SetEnv(ctx, "default", "", "web", EnvChange{Secrets: map[string]*string{"NPM_TOKEN": nil}}, t0)
	if err != nil || web.BuildVars["NPM_TOKEN"] != "" || !slices.Equal(rebuilt(change), []string{"web"}) {
		t.Fatalf("removed: %v %v %v", web.BuildVars, rebuilt(change), err)
	}
	finishBuild(t, s, 5)

	// A rollback keeps the image it restores.
	_, change, err = s.Rollback(ctx, "default", "", "web", 1, t0)
	if err != nil || len(change.Rebuilt) != 0 {
		t.Fatalf("rollback built: %v %v", rebuilt(change), err)
	}
}

func TestBuildVariablesAreChecked(t *testing.T) {
	s := openStore(t)
	deployedWithDB(t, s)
	for name, scopes := range map[string]map[string]BuildScope{
		"missing":  {"NOPE": ScopeBuild},
		"reserved": {"SLIPWAY_SERVICE": ScopeBuild},
	} {
		if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: scopes}, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A service that runs an image builds nothing.
	_, _, err := s.SetEnv(ctx, "default", "", "db", EnvChange{Scopes: map[string]BuildScope{"HOST": ScopeBuild}}, t0)
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("image service: %v", err)
	}
	for _, name := range []string{"A-B", "1A", "A.B", "GIT_AUTH_TOKEN", "SLIPWAY_X", ""} {
		if ValidBuildName(name) == nil {
			t.Errorf("%q accepted", name)
		}
	}
}
