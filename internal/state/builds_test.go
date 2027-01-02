package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

const (
	sha1 = "1111111111111111111111111111111111111111"
	sha2 = "2222222222222222222222222222222222222222"
	sha3 = "3333333333333333333333333333333333333333"
)

func TestGitSourceNormalized(t *testing.T) {
	good := []struct {
		in, repo, branch, dockerfile, context string
	}{
		{"https://github.com/acme/web", "https://github.com/acme/web.git", "main", "Dockerfile", ""},
		{"https://GitHub.com/acme/web.git/", "https://github.com/acme/web.git", "main", "Dockerfile", ""},
		{"https://git.example.com/group/sub/app", "https://git.example.com/group/sub/app.git", "main", "Dockerfile", ""},
	}
	for _, c := range good {
		g, err := GitSource{Repository: c.in}.Normalized()
		if err != nil || g.Repository != c.repo || g.Branch != c.branch || g.Dockerfile != c.dockerfile || g.Context != c.context {
			t.Errorf("%s: %+v, %v", c.in, g, err)
		}
	}
	g, err := GitSource{Repository: "https://github.com/a/b", Branch: "refs/heads/release/v2", Dockerfile: "./deploy/Dockerfile", Context: "./site/"}.Normalized()
	if err != nil || g.Branch != "release/v2" || g.Dockerfile != "deploy/Dockerfile" || g.Context != "site" {
		t.Errorf("got %+v, %v", g, err)
	}
	bad := []GitSource{
		{Repository: "http://github.com/a/b"},
		{Repository: "git@github.com:a/b.git"},
		{Repository: "https://user:pw@github.com/a/b"},
		{Repository: "https://github.com"},
		{Repository: "https://github.com/a/b?x=1"},
		{Repository: "https://github.com/a/b", Branch: "a..b"},
		{Repository: "https://github.com/a/b", Branch: "-x"},
		{Repository: "https://github.com/a/b", Branch: "with space"},
		{Repository: "https://github.com/a/b", Dockerfile: "../Dockerfile"},
		{Repository: "https://github.com/a/b", Dockerfile: "/etc/passwd"},
		{Repository: "https://github.com/a/b", Dockerfile: "."},
		{Repository: "https://github.com/a/b", Context: "../.."},
		{Repository: "https://github.com/a/b", Builder: "nixpacks"},
	}
	for _, b := range bad {
		if g, err := b.Normalized(); err == nil {
			t.Errorf("%+v accepted as %+v", b, g)
		}
	}
	// The builder: auto by default, and a custom Dockerfile path means that
	// Dockerfile.
	for _, c := range []struct {
		in   GitSource
		want string
	}{
		{GitSource{Repository: "https://github.com/a/b"}, ""},
		{GitSource{Repository: "https://github.com/a/b", Builder: "Auto"}, ""},
		{GitSource{Repository: "https://github.com/a/b", Builder: "railpack"}, BuilderRailpack},
		{GitSource{Repository: "https://github.com/a/b", Builder: "dockerfile"}, BuilderDockerfile},
		{GitSource{Repository: "https://github.com/a/b", Dockerfile: "deploy/Dockerfile"}, BuilderDockerfile},
		{GitSource{Repository: "https://github.com/a/b", Dockerfile: "./Dockerfile"}, ""},
	} {
		g, err := c.in.Normalized()
		if err != nil || g.BuildWith() != c.want {
			t.Errorf("%+v builds with %q (%v), want %q", c.in, g.BuildWith(), err, c.want)
		}
	}
	owner, name, ok := GitSource{Repository: "https://github.com/acme/web.git"}.GitHubRepo()
	if !ok || owner != "acme" || name != "web" {
		t.Errorf("GitHubRepo = %q %q %v", owner, name, ok)
	}
	if _, _, ok := (GitSource{Repository: "https://gitlab.com/acme/web.git"}).GitHubRepo(); ok {
		t.Error("gitlab counted as GitHub")
	}
}

func putGit(t *testing.T, s *PostgresStore, spec workload.Spec, git GitSource, token *string, pinned string) (Service, error) {
	t.Helper()
	svc, _, err := s.PutService(ctx, "default", "", spec, ServiceOptions{Git: &git, GitToken: token, PinnedNode: pinned}, t0)
	return svc, err
}

func strPtr(s string) *string { return &s }

func TestGitServicesBuildOnBuildersAndRunAnywhere(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	enroll(t, s, "n2", t0.Add(1))
	git := GitSource{Repository: "https://github.com/acme/web"}

	if _, err := putGit(t, s, workload.Spec{Name: "web"}, git, nil, ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "dok nodes builder") {
		t.Fatalf("without builders: %v", err)
	}
	gen := generation(t, s, "n2")
	node, change, err := s.SetBuilder(ctx, "n2", &BuilderSettings{CPUMillis: 2000})
	if err != nil || node.Builder == nil || node.Builder.CPUMillis != 2000 || generation(t, s, "n2") != gen+1 || len(change.Nodes) != 1 {
		t.Fatalf("SetBuilder: %+v %+v %v", node, change, err)
	}
	if _, _, err := s.SetBuilder(ctx, "n9", &BuilderSettings{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown node: %v", err)
	}
	if _, _, err := s.SetBuilder(ctx, "n2", &BuilderSettings{MemoryBytes: 1 << 20}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tiny memory: %v", err)
	}

	// Pinned to a server that is not a builder: it runs there, and builds on
	// the builder.
	svc, err := putGit(t, s, workload.Spec{Name: "web"}, git, nil, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if svc.NodeID != "n1" || svc.Spec.Image != "" || svc.Deploy.Number != 0 || svc.Git == nil ||
		svc.Git.Repository != "https://github.com/acme/web.git" || svc.GitTokenSet {
		t.Fatalf("service %+v", svc)
	}
	if id, secret, err := s.Webhook(ctx, svc.ID); err != nil || len(id) != 24 || len(secret) != 64 {
		t.Fatalf("webhook %q %q %v", id, secret, err)
	}
	if _, err := putGit(t, s, workload.Spec{Name: "web", Image: "nginx"}, git, nil, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("image and git: %v", err)
	}
	b, change, err := s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: sha1, Trigger: TriggerManual}, t0)
	if err != nil || !slices.Equal(change.Nodes, []string{"n2"}) {
		t.Fatalf("queue: %+v %+v %v", b, change, err)
	}
	if jobs, err := s.ActiveBuilds(ctx, "n2"); err != nil || len(jobs) != 1 || jobs[0].Workload != "default-web" {
		t.Fatalf("builder's builds: %+v %v", jobs, err)
	}
	if jobs, err := s.ActiveBuilds(ctx, "n1"); err != nil || len(jobs) != 0 {
		t.Fatalf("runner's builds: %+v %v", jobs, err)
	}
	if _, _, err := s.SetBuilder(ctx, "n2", nil); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "default/web") {
		t.Fatalf("stop a builder while it builds: %v", err)
	}

	// The builder reports the build; the service deploys where it runs.
	out, err := s.UpdateBuild(ctx, "n2", "default-web", 1, BuildUpdate{Status: BuildSucceeded}, t0.Add(time.Minute))
	if err != nil || !out.Deployed || out.Service.NodeID != "n1" || !slices.Contains(out.Change.Nodes, "n1") || !slices.Contains(out.Change.Nodes, "n2") {
		t.Fatalf("settle: %+v %v", out, err)
	}
	if nodes, err := s.BuildNodes(ctx, []string{b.Image, "nginx:1"}); err != nil || len(nodes) != 1 || nodes[b.Image] != "n2" {
		t.Fatalf("build nodes: %v %v", nodes, err)
	}
	if keep, err := s.RegistryKeep(ctx, "n2"); err != nil || !slices.Equal(keep, []string{b.Image}) {
		t.Fatalf("keep: %v %v", keep, err)
	}
	if _, _, err := s.SetBuilder(ctx, "n2", nil); err != nil {
		t.Fatalf("stop a builder with no builds: %v", err)
	}
}

func TestBuildLifecycle(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	git := GitSource{Repository: "https://github.com/acme/web", Context: "site"}
	svc, err := putGit(t, s, workload.Spec{Name: "web", Env: map[string]string{"A": "1"}}, git, strPtr("ghp_x"), "")
	if err != nil {
		t.Fatal(err)
	}
	if !svc.GitTokenSet {
		t.Fatal("token not recorded")
	}
	if _, _, err := s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: "abc", Trigger: TriggerManual}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("short commit: %v", err)
	}

	gen := generation(t, s, "n1")
	b1, change, err := s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: sha1, Trigger: TriggerChange, Title: "First\n\nbody"}, t0)
	if err != nil || b1.Number != 1 || b1.Image != "dokforge.local/default-web:b1-111111111111" || b1.Title != "First" ||
		len(change.Nodes) != 1 || generation(t, s, "n1") != gen+1 {
		t.Fatalf("queue: %+v %+v %v", b1, change, err)
	}
	jobs, err := s.ActiveBuilds(ctx, "n1")
	if err != nil || len(jobs) != 1 || jobs[0].Workload != "default-web" || jobs[0].Source.Context != "site" || !jobs[0].Private {
		t.Fatalf("jobs %+v %v", jobs, err)
	}
	if tok, repo, err := s.BuildToken(ctx, "n1", "default-web", 1); err != nil || tok != "ghp_x" || !strings.HasPrefix(repo, "https://") {
		t.Fatalf("token %q %v", tok, err)
	}
	if _, _, err := s.BuildToken(ctx, "n2", "default-web", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("token for another node: %v", err)
	}
	// A build of another repository than the token is for does not get it.
	if _, err := s.pool.Exec(ctx, `UPDATE builds SET source = jsonb_set(source, '{repository}', '"https://evil.example/a/b.git"') WHERE service_id = $1`, svc.ID); err != nil {
		t.Fatal(err)
	}
	if tok, _, err := s.BuildToken(ctx, "n1", "default-web", 1); err != nil || tok != "" {
		t.Fatalf("a token for another repository: %q %v", tok, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE builds SET source = jsonb_set(source, '{repository}', to_jsonb($2::text)) WHERE service_id = $1`, svc.ID, svc.Git.Repository); err != nil {
		t.Fatal(err)
	}

	// Running: the log is kept.
	out, err := s.UpdateBuild(ctx, "n1", "default-web", 1, BuildUpdate{Status: BuildRunning, Log: "step 1\n", LogSize: 7}, t0)
	if err != nil || out.Settled || out.Build.Status != BuildRunning || out.Build.StartedAt == nil {
		t.Fatalf("running: %+v %v", out, err)
	}
	// The service says what its build is at, while it runs.
	if _, err := s.UpdateBuild(ctx, "n1", "default-web", 1, BuildUpdate{Status: BuildRunning, Log: strings.Repeat("x", 40<<10) + "\n#8 [4/6] RUN npm ci\n", LogSize: 7}, t0); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetService(ctx, "default", "", "web"); err != nil || got.Build.Progress == nil || !got.Build.Progress.StartedAt.Equal(t0) ||
		got.Build.Progress.Doing != "npm ci" || got.Build.Progress.Step != 4 || got.Build.Progress.Steps != 6 {
		t.Fatalf("progress: %+v %v", got.Build.Progress, err)
	}
	if _, err := s.UpdateBuild(ctx, "n1", "default-web", 1, BuildUpdate{Status: BuildRunning, Log: "step 1\n", LogSize: 7}, t0); err != nil {
		t.Fatal(err)
	}

	// A second build cancels the first; a late report of the first is ignored.
	b2, _, err := s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: sha2, Trigger: TriggerPush}, t0)
	if err != nil || b2.Number != 2 {
		t.Fatal(b2, err)
	}
	if out, err := s.UpdateBuild(ctx, "n1", "default-web", 1, BuildUpdate{Status: BuildSucceeded}, t0); err != nil || out.Settled {
		t.Fatalf("canceled build settled: %+v %v", out, err)
	}
	if got, _ := s.GetBuild(ctx, "default", "", "web", 1); got.Status != BuildCanceled || got.Message != "superseded by build #2" || got.Log != "step 1\n" {
		t.Fatalf("build 1 = %+v", got)
	}
	// Reports for other nodes' services do nothing.
	if out, err := s.UpdateBuild(ctx, "n2", "default-web", 2, BuildUpdate{Status: BuildFailed}, t0); err != nil || out.Settled {
		t.Fatalf("other node: %+v %v", out, err)
	}

	// Success deploys the current spec with the build's image.
	gen = generation(t, s, "n1")
	out, err = s.UpdateBuild(ctx, "n1", "default-web", 2, BuildUpdate{Status: BuildSucceeded, Log: "done\n", LogSize: 1000}, t0)
	if err != nil || !out.Settled || !out.Deployed || out.Build.Deploy != 1 || out.Service.Deploy.Number != 1 ||
		out.Service.Spec.Image != b2.Image || out.Service.Spec.Env["A"] != "1" || generation(t, s, "n1") != gen+1 {
		t.Fatalf("success: %+v %v", out, err)
	}
	if jobs, _ := s.ActiveBuilds(ctx, "n1"); len(jobs) != 0 {
		t.Fatalf("still active: %+v", jobs)
	}
	if d, err := s.BuildForDeploy(ctx, svc.ID, 1); err != nil || d.Number != 2 {
		t.Fatalf("build for deploy: %+v %v", d, err)
	}
	if ds, _ := s.ListDeploys(ctx, "default", "", "web", 10); len(ds) != 1 || ds[0].Message != "build #2" {
		t.Fatalf("deploys %+v", ds)
	}

	if got, err := s.GetService(ctx, "default", "", "web"); err != nil || got.Build.Progress != nil {
		t.Fatalf("a finished build is at %+v %v", got.Build.Progress, err)
	}

	// Changing the env keeps the built image, without a token change.
	svc, err = putGit(t, s, workload.Spec{Name: "web", Env: map[string]string{"A": "2"}}, git, nil, "")
	if err != nil || svc.Spec.Image != b2.Image || svc.Deploy.Number != 2 || !svc.GitTokenSet {
		t.Fatalf("env change: %+v %v", svc, err)
	}
	// The same again changes nothing.
	if again, err := putGit(t, s, workload.Spec{Name: "web", Env: map[string]string{"A": "2"}}, git, nil, ""); err != nil || again.Deploy.Number != 2 {
		t.Fatalf("same again: %+v %v", again, err)
	}

	// A failed build deploys nothing and leaves the desired state.
	s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: sha3, Trigger: TriggerManual}, t0)
	gen = generation(t, s, "n1")
	out, err = s.UpdateBuild(ctx, "n1", "default-web", 3, BuildUpdate{Status: BuildFailed, Message: "failed to solve"}, t0)
	if err != nil || !out.Settled || out.Deployed || out.Build.Status != BuildFailed || generation(t, s, "n1") != gen+1 {
		t.Fatalf("failure: %+v %v", out, err)
	}
	cur, _ := s.GetService(ctx, "default", "", "web")
	if cur.Deploy.Number != 2 || cur.Build.Number != 3 || cur.Build.Status != BuildFailed || cur.Build.Message != "failed to solve" {
		t.Fatalf("after failure: deploy %+v build %+v", cur.Deploy, cur.Build)
	}

	builds, err := s.ListBuilds(ctx, "default", "", "web", 10)
	if err != nil || len(builds) != 3 || builds[0].Number != 3 || builds[0].Log != "" || builds[2].Trigger != TriggerChange {
		t.Fatalf("list %+v %v", builds, err)
	}
	if _, err := s.GetBuild(ctx, "default", "", "web", 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing build: %v", err)
	}

	// The webhook finds the service.
	id, secret, _ := s.Webhook(ctx, svc.ID)
	found, gotSecret, err := s.ServiceByWebhook(ctx, id)
	if err != nil || found.ID != svc.ID || gotSecret != secret {
		t.Fatalf("by webhook: %+v %v", found, err)
	}
	if _, _, err := s.ServiceByWebhook(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown webhook: %v", err)
	}

	// Clearing the token, then leaving git, removes it.
	svc, _ = putGit(t, s, workload.Spec{Name: "web"}, git, strPtr(""), "")
	if svc.GitTokenSet {
		t.Fatal("token not cleared")
	}
	putGit(t, s, workload.Spec{Name: "web"}, git, strPtr("ghp_y"), "")
	svc, _ = put(t, s, "default", workload.Spec{Name: "web", Image: "nginx:1"}, "")
	if svc.Git != nil || svc.GitTokenSet {
		t.Fatalf("left git: %+v", svc)
	}
	if tok, _ := s.GitToken(ctx, svc.ID, git.Repository); tok != "" {
		t.Fatalf("token kept: %q", tok)
	}
	if _, _, err := s.ServiceByWebhook(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("webhook of a service not built from git: %v", err)
	}
}

func TestSucceededBuildThatIsNotLatest(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	s.SetBuilder(ctx, "n1", &BuilderSettings{})
	svc, err := putGit(t, s, workload.Spec{Name: "web"}, GitSource{Repository: "https://github.com/acme/web"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: sha1, Trigger: TriggerChange}, t0)
	s.UpdateBuild(ctx, "n1", "default-web", 1, BuildUpdate{Status: BuildRunning}, t0)
	// Build 1 is canceled by 2, so make 2 finish first and look at a third
	// path: 2 succeeds after 3 was queued.
	s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: sha2, Trigger: TriggerPush}, t0)
	if _, err := s.pool.Exec(ctx, "INSERT INTO builds (service_id, number, source, commit, branch, trigger, image, status, created_at) "+
		"SELECT service_id, 3, source, commit, branch, trigger, image, 'failed', created_at FROM builds WHERE number = 2"); err != nil {
		t.Fatal(err)
	}
	out, err := s.UpdateBuild(ctx, "n1", "default-web", 2, BuildUpdate{Status: BuildSucceeded}, t0)
	if err != nil || !out.Settled || out.Deployed || out.NotDeployed != "build #3 is newer" || out.Build.Message != "not deployed: build #3 is newer" {
		t.Fatalf("outcome %+v %v", out, err)
	}
}

// A service's git token is for the repository it was given for.
func TestGitTokenStaysWithItsRepository(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	spec := workload.Spec{Name: "web"}
	svc, err := putGit(t, s, spec, GitSource{Repository: "https://github.com/acme/web"}, strPtr("ghp_x"), "")
	if err != nil || !svc.GitTokenSet {
		t.Fatalf("%+v %v", svc, err)
	}
	if svc, err = putGit(t, s, spec, GitSource{Repository: "https://github.com/acme/web.git", Branch: "dev"}, nil, ""); err != nil || !svc.GitTokenSet {
		t.Fatalf("another branch loses the token: %v", err)
	}
	if svc, err = putGit(t, s, spec, GitSource{Repository: "https://evil.example/acme/web"}, nil, ""); err != nil || svc.GitTokenSet {
		t.Fatalf("another repository keeps the token: %v", err)
	}
	if tok, err := s.GitToken(ctx, svc.ID, svc.Git.Repository); err != nil || tok != "" {
		t.Fatalf("token %q %v", tok, err)
	}
}

// Images DokForge built, and the files of what was deleted, stay with their
// project.
func TestProjectsKeepApart(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	for _, p := range []string{"shop", "shop-staging"} {
		if _, err := s.CreateProject(ctx, p, t0); err != nil {
			t.Fatal(err)
		}
	}
	foreign := workload.Spec{Name: "web", Image: "dokforge.local/shop-staging-api:b1-abc"}
	if _, _, err := s.PutService(ctx, "shop", "", foreign, ServiceOptions{}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("ran another project's image: %v", err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx"}, "")
	if _, _, err := s.SetImage(ctx, "shop", "", "web", foreign.Image, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("changed to another project's image: %v", err)
	}

	files := workload.Spec{Name: "files", Image: "nginx", Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}
	put(t, s, "shop-staging", files, "")
	if _, err := s.DeleteProject(ctx, "shop-staging", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", "", t0); err != nil {
		t.Fatal(err)
	}
	files.Name = "other"
	if _, _, err := s.PutService(ctx, "shop", "staging", files, ServiceOptions{}, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("took over a deleted project's files: %v", err)
	}
	// The same project, made again, has its files as before.
	if _, err := s.CreateProject(ctx, "shop-staging", t0); err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop-staging", files, "")
}

// A server is given its jobs in parts, the running ones always, so that a long
// queue does not make what it is sent, or its reports, too large.
func TestActiveBuildsAreBounded(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	svc, err := putGit(t, s, workload.Spec{Name: "web"}, GitSource{Repository: "https://github.com/acme/web"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.QueueBuild(ctx, svc.ID, BuildRequest{Commit: strings.Repeat("1", 40), Trigger: TriggerManual}, t0); err != nil {
		t.Fatal(err)
	}
	// More like it, the last of them running.
	if _, err := s.pool.Exec(ctx, `INSERT INTO builds
		SELECT (jsonb_populate_record(b, jsonb_build_object('number', i, 'created_at', $1::timestamptz + i * interval '1 minute',
			'status', CASE WHEN i = 80 THEN 'running' ELSE 'queued' END))).*
		FROM builds b, generate_series(2, 80) i`, t0); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.ActiveBuilds(ctx, "n1")
	if err != nil || len(jobs) != MaxJobsSent || jobs[0].Number != 80 || jobs[1].Number != 1 || jobs[2].Number != 2 {
		t.Fatalf("%d jobs, %v", len(jobs), err)
	}
}
