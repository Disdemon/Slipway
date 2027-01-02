package state

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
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
	out, err := s.UpdateBuild(ctx, "n1", "default-web", number, BuildUpdate{Status: BuildSucceeded, Variables: true}, t0)
	if err != nil || !out.Settled || !out.Deployed || len(out.Change.Rebuilt) != 0 {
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
	// The password inside DB_URL is masked by itself too.
	if !slices.Equal(got.Variables, want) || !slices.Equal(got.Mask, []string{"p4ssword"}) ||
		len(got.Missing) != 0 || len(got.VariablesKey) != 32 || len(got.SecretsKey) != 32 {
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
		"reserved": {"DOKFORGE_SERVICE": ScopeBuild},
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
	for _, name := range []string{"A-B", "1A", "A.B", "GIT_AUTH_TOKEN", "DOKFORGE_X", "BUILDKIT_SYNTAX", ""} {
		if ValidBuildName(name) == nil {
			t.Errorf("%q accepted", name)
		}
	}
}

// setAPI changes web's API_URL, which its builds get, and returns what the
// change did.
func setAPI(t *testing.T, s *PostgresStore, value string) Change {
	t.Helper()
	web, err := s.GetService(ctx, "default", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	env := maps.Clone(web.Spec.Env)
	env["API_URL"] = value
	_, change, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Env: env}, t0)
	if err != nil {
		t.Fatal(err)
	}
	return change
}

func push(t *testing.T, s *PostgresStore, serviceID, commit string) int {
	t.Helper()
	b, _, err := s.QueueBuild(ctx, serviceID, BuildRequest{Commit: commit, Trigger: TriggerPush}, t0)
	if err != nil {
		t.Fatal(err)
	}
	return b.Number
}

func TestVariableChangesBuildTheRunningCommit(t *testing.T) {
	s := openStore(t)
	svc := deployedWithDB(t, s)
	if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{
		Scopes: map[string]BuildScope{"API_URL": ScopeBuild, "DB_URL": ScopeBuild}}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 2)
	builds := func(c Change) string {
		t.Helper()
		if len(c.Rebuilt) != 1 {
			t.Fatalf("builds %+v, not built %+v", c.Rebuilt, c.NotRebuilt)
		}
		return c.Rebuilt[0].Build.Commit
	}

	// A newer commit that failed is not tried again by a variable.
	n := push(t, s, svc.ID, sha2)
	if _, err := s.UpdateBuild(ctx, "n1", "default-web", n, BuildUpdate{Status: BuildFailed}, t0); err != nil {
		t.Fatal(err)
	}
	if got := builds(setAPI(t, s, "https://two")); got != sha1 {
		t.Fatalf("built %s after a failed push, want the running %s", got, sha1)
	}
	finishBuild(t, s, 4)

	// One still building was about to be deployed, and still is.
	push(t, s, svc.ID, sha2)
	if got := builds(setAPI(t, s, "https://three")); got != sha2 {
		t.Fatalf("built %s while %s was building", got, sha2)
	}
	finishBuild(t, s, 6)

	// After a rollback nothing is built: not the commit rolled back from,
	// by the service's own variable or one it refers to.
	finishBuild(t, s, push(t, s, svc.ID, sha3))
	if _, _, err := s.Rollback(ctx, "default", "", "web", 0, t0); err != nil {
		t.Fatal(err)
	}
	change := setAPI(t, s, "https://four")
	if len(change.Rebuilt) != 0 || len(change.NotRebuilt) != 1 || change.NotRebuilt[0].Commit != sha2 ||
		!strings.Contains(change.NotRebuilt[0].Reason, "rollback") {
		t.Fatalf("after a rollback: built %+v, not built %+v", change.Rebuilt, change.NotRebuilt)
	}
	// That change deployed the restored image, so the next one builds it.
	if got := builds(setAPI(t, s, "https://five")); got != sha2 {
		t.Fatalf("built %s, want the restored %s", got, sha2)
	}
}

func TestReferencedChangesDoNotBuildAfterARollback(t *testing.T) {
	s := openStore(t)
	deployedWithDB(t, s)
	if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{"DB_URL": ScopeBuild}}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 2)
	if _, _, err := s.Rollback(ctx, "default", "", "web", 1, t0); err != nil {
		t.Fatal(err)
	}
	_, change, err := s.SetEnv(ctx, "default", "", "db", EnvChange{Secrets: map[string]*string{"PASSWORD": strPtr("n3wpassword")}}, t0)
	if err != nil || len(change.Rebuilt) != 0 || len(change.NotRebuilt) != 1 || change.NotRebuilt[0].Service.Name != "web" {
		t.Fatalf("%v: built %+v, not built %+v", err, change.Rebuilt, change.NotRebuilt)
	}
}

func TestOldBuildersDoNotDeployWithoutVariables(t *testing.T) {
	s := openStore(t)
	deployedWithDB(t, s)
	before, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{"API_URL": ScopeBuild}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	// An agent from before build variables does not say it passed them.
	out, err := s.UpdateBuild(ctx, "n1", "default-web", 2, BuildUpdate{Status: BuildSucceeded}, t0)
	if err != nil || out.Deployed || out.Build.Status != BuildFailed || !strings.Contains(out.Build.Message, "too old") {
		t.Fatalf("%v: deployed %v, build %+v", err, out.Deployed, out.Build)
	}
	after, err := s.GetService(ctx, "default", "", "web")
	if err != nil || after.Spec.Image != before.Spec.Image {
		t.Fatalf("image %q → %q: %v", before.Spec.Image, after.Spec.Image, err)
	}
}

func TestCopiesOfUploadedSourceBuildIt(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	web, err := putGit(t, s, workload.Spec{Name: "web", Env: map[string]string{"API_URL": "https://api"}},
		GitSource{Repository: UploadRepository}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.QueueBuild(ctx, web.ID, BuildRequest{Commit: first, Trigger: TriggerChange}, t0); err != nil {
		t.Fatal(err)
	}
	finishUpload := func(number int) {
		t.Helper()
		out, err := s.UpdateBuild(ctx, "n1", "default-web", number, BuildUpdate{Status: BuildSucceeded, Variables: true}, t0)
		if err != nil || !out.Deployed {
			t.Fatalf("finish build %d: %+v %v", number, out, err)
		}
		if _, err := s.FinishDeploy(ctx, web.ID, out.Build.Deploy, DeploySucceeded, "", t0); err != nil {
			t.Fatal(err)
		}
	}
	finishUpload(1)
	if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{"API_URL": ScopeBuild}}, t0); err != nil {
		t.Fatal(err)
	}
	finishUpload(2)
	// A newer upload that fails: the running one is kept, and is what the
	// copy builds.
	n, _, err := s.QueueBuild(ctx, web.ID, BuildRequest{Commit: second, Trigger: TriggerManual}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateBuild(ctx, "n1", "default-web", n.Number, BuildUpdate{Status: BuildFailed}, t0); err != nil {
		t.Fatal(err)
	}
	inUse, err := s.UploadsInUse(ctx)
	if err != nil || !slices.Contains(inUse, first) || !slices.Contains(inUse, second) {
		t.Fatalf("uploads kept %v: %v", inUse, err)
	}
	cp, err := s.CreateEnvironment(ctx, "default", "staging", "production", t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(cp.Build) != 1 || cp.Uploads["web"] != first || cp.Services[0].Spec.Image != "" {
		t.Fatalf("copy: build %+v, uploads %v, services %+v", cp.Build, cp.Uploads, cp.Services)
	}
}

// A build a variable change starts is a new rollout like any other, so the
// pre-deploy command runs before it takes traffic.
func TestVariableRebuildsRunThePreDeployCommand(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	web, err := putGit(t, s, workload.Spec{Name: "web", Env: map[string]string{"API_URL": "https://one"}},
		GitSource{Repository: "https://github.com/acme/web"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	// Set before the first build, when there is no image to deploy, the
	// command is still saved.
	migrate := &workload.PreDeploy{Command: "migrate"}
	if _, _, err := s.SetPreDeploy(ctx, "default", "", "web", migrate, t0); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetService(ctx, "default", "", "web"); err != nil || got.Spec.PreDeploy == nil {
		t.Fatalf("command not saved before the first build: %+v %v", got.Spec, err)
	}
	if _, _, err := s.QueueBuild(ctx, web.ID, BuildRequest{Commit: sha1, Trigger: TriggerChange}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 1)
	if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{
		"API_URL": ScopeBuildOnly}}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 2)

	change := setAPI(t, s, "https://two")
	if len(change.Rebuilt) != 1 {
		t.Fatalf("built %+v", change.Rebuilt)
	}
	out, err := s.UpdateBuild(ctx, "n1", "default-web", 3, BuildUpdate{Status: BuildSucceeded, Variables: true}, t0)
	if err != nil || !out.Deployed {
		t.Fatalf("%+v %v", out, err)
	}
	after, err := s.GetService(ctx, "default", "", "web")
	if err != nil || !after.NeedsPreDeploy() || after.Deploy.Status != DeployPending {
		t.Fatalf("the rebuilt image's deploy runs no command: %+v %v", after.Deploy, err)
	}
	if _, ok := after.Workload().Env["API_URL"]; ok {
		t.Fatal("the command's container would get a build-only variable")
	}
}

// DokForge's own rollback of a failed deploy, such as one whose pre-deploy
// command failed, must not stop the fix from building: the image it runs is
// the good one, and its commit is what gets built.
func TestVariablesStillBuildAfterAFailedDeploy(t *testing.T) {
	s := openStore(t)
	svc := deployedWithDB(t, s)
	if _, _, err := s.SetEnv(ctx, "default", "", "web", EnvChange{Scopes: map[string]BuildScope{"API_URL": ScopeBuild}}, t0); err != nil {
		t.Fatal(err)
	}
	finishBuild(t, s, 2)
	n := push(t, s, svc.ID, sha2)
	out, err := s.UpdateBuild(ctx, "n1", "default-web", n, BuildUpdate{Status: BuildSucceeded, Variables: true}, t0)
	if err != nil || !out.Deployed {
		t.Fatalf("%+v %v", out, err)
	}
	failed, err := s.FinishDeploy(ctx, svc.ID, out.Build.Deploy, DeployFailed, "pre-deploy failed", t0)
	if err != nil || failed.RolledBackTo == 0 {
		t.Fatalf("no automatic rollback: %+v %v", failed, err)
	}
	change := setAPI(t, s, "https://fixed")
	if len(change.Rebuilt) != 1 || change.Rebuilt[0].Build.Commit != sha1 || len(change.NotRebuilt) != 0 {
		t.Fatalf("after a failed deploy: built %+v, not built %+v", change.Rebuilt, change.NotRebuilt)
	}
}
