package agent_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/agent"
	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

const (
	headSHA = "1111111111111111111111111111111111111111"
	pushSHA = "2222222222222222222222222222222222222222"
)

// fakeGitHub records commit statuses.
type fakeGitHub struct {
	mu       sync.Mutex
	statuses []string
}

func (f *fakeGitHub) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var st gitsource.Status
		_ = json.NewDecoder(r.Body).Decode(&st)
		if r.Header.Get("Authorization") != "Bearer ghp_x" || st.Context != "dokforge/default/web" {
			t.Errorf("status request %s %q %+v", r.URL.Path, r.Header.Get("Authorization"), st)
		}
		sha := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		f.mu.Lock()
		f.statuses = append(f.statuses, sha[:1]+" "+st.State+" "+st.Description)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeGitHub) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.mu.Lock()
		got := append([]string(nil), f.statuses...)
		f.mu.Unlock()
		for _, s := range got {
			if s == want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no commit status %q in %q", want, got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBuildFromGitDeploys(t *testing.T) {
	gh := &fakeGitHub{}
	api := gh.serve(t)
	// Where the host says the branch is.
	var at atomic.Pointer[string]
	head, pushed := headSHA, pushSHA
	at.Store(&head)
	c := startClusterWith(t, func(cfg *controlplane.Config) {
		cfg.GitHubAPI = api.URL
		cfg.PublicURL = "https://dok.example.com/"
		cfg.ResolveBranch = func(_ context.Context, repo, branch, token string) (string, error) {
			if repo != "https://github.com/acme/web.git" || branch != "main" || token != "ghp_x" {
				return "", fmt.Errorf("resolve %s %s %q", repo, branch, token)
			}
			return *at.Load(), nil
		}
	})
	dataDir := t.TempDir()
	id, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := runAgent(t, ctx(t), dataDir)
	bg := context.Background()
	if _, err := c.cp.SetBuilder(bg, id.NodeID, &state.BuilderSettings{CPUMillis: 2000}); err != nil {
		t.Fatal(err)
	}

	token := "ghp_x"
	svc, err := c.cp.PutService(bg, "default", "", workload.Spec{Name: "web"}, state.ServiceOptions{
		Git:      &state.GitSource{Repository: "https://github.com/acme/web"},
		GitToken: &token,
	})
	if err != nil {
		t.Fatal(err)
	}
	if svc.Build.Number != 1 || svc.Build.Commit != headSHA || svc.Deploy.Number != 0 {
		t.Fatalf("service %+v", svc.Service)
	}
	gh.waitFor(t, "1 pending Building as build #1")

	// The builder gets the build, and nothing to run yet.
	waitForGeneration(t, a, c.generation(t, id.NodeID))
	ds := a.Current()
	if ds.GetBuilder().GetCpuMillis() != 2000 || len(ds.GetWorkloads()) != 0 || len(ds.GetBuilds()) != 1 {
		t.Fatalf("desired state %v", ds)
	}
	job := ds.GetBuilds()[0]
	if job.GetWorkload() != "default-web" || job.GetImage() != "dokforge.local/default-web:b1-111111111111" ||
		job.GetRepository() != "https://github.com/acme/web.git" || job.GetDockerfile() != "Dockerfile" || !job.GetPrivate() {
		t.Fatalf("build %v", job)
	}
	for _, b := range ds.GetBuilds() {
		if strings.Contains(fmt.Sprint(b), "ghp_x") {
			t.Fatal("the token is in the desired state")
		}
	}

	// The token comes on request, for that build only.
	if got, err := a.BuildSecrets(bg, "default-web", 1); err != nil || got.GetGitToken() != "ghp_x" {
		t.Fatalf("secrets %v %v", got, err)
	}
	if _, err := a.BuildSecrets(bg, "default-web", 7); err == nil {
		t.Fatal("got a token for a build that does not exist")
	}

	report := func(builds []*agentv1.BuildStatus, workloads ...*agentv1.WorkloadStatus) {
		a.SetStatus(&agentv1.ReportStatusRequest{Generation: c.generation(t, id.NodeID), Builds: builds, Workloads: workloads})
	}
	waitBuild := func(number int, status state.BuildStatus) state.Build {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			b, err := c.cp.GetBuild(bg, "default", "", "web", number)
			if err == nil && b.Status == status {
				return b
			}
			if time.Now().After(deadline) {
				t.Fatalf("build #%d never became %s: %+v %v", number, status, b, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	report([]*agentv1.BuildStatus{{Workload: "default-web", Number: 1, State: agentv1.BuildState_BUILD_STATE_RUNNING, LogTail: "#1 load\x1b[0m\n", LogSize: 9}})
	if b := waitBuild(1, state.BuildRunning); b.Log != "#1 load\n" || b.LogSize != 9 {
		t.Fatalf("running build %+v", b)
	}
	report([]*agentv1.BuildStatus{{Workload: "default-web", Number: 1, State: agentv1.BuildState_BUILD_STATE_SUCCEEDED, LogTail: "done\n", LogSize: 20}})
	if b := waitBuild(1, state.BuildSucceeded); b.Deploy != 1 {
		t.Fatalf("succeeded build %+v", b)
	}
	gh.waitFor(t, "1 pending Built; deploying as deploy #1")

	// The deploy runs the built image, and the build leaves the desired state.
	waitForGeneration(t, a, c.generation(t, id.NodeID))
	ds = a.Current()
	if len(ds.GetBuilds()) != 0 || len(ds.GetWorkloads()) != 1 || ds.GetWorkloads()[0].GetImage() != job.GetImage() || ds.GetWorkloads()[0].GetDeploy() != 1 {
		t.Fatalf("desired state %v", ds)
	}
	services, _ := c.cp.ListServices(bg, "default", "")
	report(nil, &agentv1.WorkloadStatus{Name: "default-web", State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, SpecHash: services[0].Workload().Hash()})
	gh.waitFor(t, "1 success Deployed as deploy #1")

	// A push to the branch builds the pushed commit.
	at.Store(&pushed)
	wh, err := c.cp.Webhook(bg, "default", "", "web")
	if err != nil || !strings.HasPrefix(wh.URL, "https://dok.example.com/hooks/git/") || wh.Path != wh.URL[len("https://dok.example.com"):] {
		t.Fatalf("webhook %+v %v", wh, err)
	}
	hookID := strings.TrimPrefix(wh.Path, controlplane.GitHooksPath)
	body := `{"ref":"refs/heads/main","after":"` + pushSHA + `","head_commit":{"message":"Add a page\n\nMore"}}`
	sign := func(secret string) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		return "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	if res := c.cp.GitHook(bg, hookID, githubDelivery("push", sign("wrong")), []byte(body)); res.Status != http.StatusUnauthorized {
		t.Fatalf("wrong signature: %+v", res)
	}
	if res := c.cp.GitHook(bg, "nope", githubDelivery("push", sign(wh.Secret)), []byte(body)); res.Status != http.StatusNotFound {
		t.Fatalf("unknown webhook: %+v", res)
	}
	if res := c.cp.GitHook(bg, hookID, githubDelivery("ping", sign(wh.Secret)), []byte(body)); res.Status != http.StatusOK || res.Message != "pong" {
		t.Fatalf("ping: %+v", res)
	}
	other := strings.Replace(body, "refs/heads/main", "refs/heads/dev", 1)
	mac := hmac.New(sha256.New, []byte(wh.Secret))
	mac.Write([]byte(other))
	if res := c.cp.GitHook(bg, hookID, githubDelivery("push", "sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(other)); res.Status != http.StatusOK || res.Build != 0 {
		t.Fatalf("push to another branch: %+v", res)
	}
	res := c.cp.GitHook(bg, hookID, githubDelivery("push", sign(wh.Secret)), []byte(body))
	if res.Status != http.StatusAccepted || res.Build != 2 {
		t.Fatalf("push: %+v", res)
	}
	b2 := waitBuild(2, state.BuildQueued)
	if b2.Commit != pushSHA || b2.Trigger != state.TriggerPush || b2.Title != "Add a page" {
		t.Fatalf("pushed build %+v", b2)
	}
	gh.waitFor(t, "2 pending Building as build #2")

	// It fails; nothing deploys and the commit says so.
	report([]*agentv1.BuildStatus{{Workload: "default-web", Number: 2, State: agentv1.BuildState_BUILD_STATE_FAILED, Message: "failed to solve: no Dockerfile"}})
	waitBuild(2, state.BuildFailed)
	gh.waitFor(t, "2 failure Build #2 failed: failed to solve: no Dockerfile")
	if services, _ := c.cp.ListServices(bg, "default", ""); services[0].Deploy.Number != 1 {
		t.Fatalf("a failed build deployed: %+v", services[0].Deploy)
	}

	// A manual build of an exact commit.
	if _, err := c.cp.Build(bg, "default", "", "web", "abc"); err == nil {
		t.Fatal("a short commit was accepted")
	}
	if b, err := c.cp.Build(bg, "default", "", "web", strings.ToUpper(pushSHA)); err != nil || b.Number != 3 || b.Trigger != state.TriggerManual {
		t.Fatalf("manual build %+v %v", b, err)
	}
}

// githubDelivery is the headers of a GitHub webhook delivery.
func githubDelivery(event, signature string) http.Header {
	return http.Header{"X-Github-Event": {event}, "X-Hub-Signature-256": {signature}}
}
