package controlplane

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// An app that keeps crashing is paused. When a restart of it fails too, it goes
// back to that paused version once, and not again and again.
func TestGoesBackOnce(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	putWeb(t, cp, "web", "app:1", nil)
	agent := &agentService{cp: cp}
	gen := uint64(0)
	send := func(st *agentv1.WorkloadStatus) {
		t.Helper()
		gen++
		if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, "n1"),
			&agentv1.ReportStatusRequest{Generation: gen, Workloads: []*agentv1.WorkloadStatus{st}}); err != nil {
			t.Fatal(err)
		}
	}
	running, failed := agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, agentv1.WorkloadState_WORKLOAD_STATE_FAILED
	first := service(t, cp, "web").Workload()
	send(&agentv1.WorkloadStatus{Name: first.Name, State: running, SpecHash: first.Hash(), ContainerId: "c1"})
	if s := service(t, cp, "web"); s.Deploy.Status != state.DeploySucceeded {
		t.Fatal(s.Deploy)
	}
	now = now.Add(time.Hour)
	crash := &agentv1.ContainerTrouble{ExitedAt: now.Unix(), ExitCode: 1, RetryAt: now.Add(5 * time.Minute).Unix()}
	// report is what the agent says of what it is asked for: the version that
	// is paused, or one that cannot start.
	report := func() {
		svc := service(t, cp, "web")
		w := svc.Workload()
		if w.Hash() == first.Hash() {
			send(&agentv1.WorkloadStatus{Name: w.Name, State: failed, SpecHash: w.Hash(), ContainerId: "c1", Trouble: crash})
			return
		}
		send(&agentv1.WorkloadStatus{Name: w.Name, State: failed, FailedSpecHash: w.Hash(),
			FailedDeploy: uint64(svc.Deploy.Number), FailedMessage: "exited with code 1"})
	}
	report()
	now = now.Add(time.Minute)
	if _, err := cp.Redeploy(ctx, "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		report()
	}
	// The crash was before the rollback, which therefore goes on.
	svc := service(t, cp, "web")
	if svc.Deploy.Number != 3 || !svc.Deploy.Automatic || svc.Deploy.Status != state.DeployPending {
		t.Fatalf("after the restart failed: %+v", svc.Deploy)
	}
	// It is tried again after the pause, and crashes again.
	now = now.Add(5 * time.Minute)
	crash = &agentv1.ContainerTrouble{ExitedAt: now.Unix(), ExitCode: 1, RetryAt: now.Add(5 * time.Minute).Unix()}
	for range 10 {
		report()
	}
	if svc := service(t, cp, "web"); svc.Deploy.Number != 3 || svc.Deploy.Status != state.DeployFailed {
		t.Fatalf("after it crashed again: %+v", svc.Deploy)
	}
}

// An image service that is to be built from git runs on as it was, in the
// version it was, until the first build is done.
func TestKeepsItsVersionUntilTheFirstBuild(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	if _, err := f.cp.CreateProject(ctx, "gh"); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	if _, err := f.cp.PutService(ctx, "gh", "", workload.Spec{Name: "web", Image: "nginx:1.27", Digest: digest}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	f.cp.finishDeploy(ctx, f.service("gh", "web"), state.DeploySucceeded, "")
	if _, err := f.cp.SetSource(ctx, "gh", "", "web", state.GitSource{Repository: "https://github.com/acme/shop"}, nil); err != nil {
		t.Fatal(err)
	}
	svc := f.service("gh", "web")
	if svc.Deploy.Number != 1 || svc.Spec.Digest != digest || !svc.Build.Status.Active() {
		t.Fatalf("deploy #%d of %s, build %s", svc.Deploy.Number, svc.Spec.PinnedImage(), svc.Build.Status)
	}
	if svc = f.finish("gh", "", "web", state.BuildSucceeded); svc.Spec.Digest != "" || svc.Deploy.Number != 2 {
		t.Fatalf("built: deploy #%d of %s", svc.Deploy.Number, svc.Spec.PinnedImage())
	}
}

// What became of a commit is told to the repository it is in, with a token that
// is for that one, whatever the service is built from by then.
func TestToldWhereTheCommitIs(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.host.set("/user", `{"id":1,"username":"bot"}`)
	if _, err := f.cp.AddGitConnection(ctx, GitConnectionRequest{Provider: "gitlab", URL: "https://git.example.com", Token: "glpat-x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.cp.CreateProject(ctx, "gl"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.cp.PutService(ctx, "gl", "", workload.Spec{Name: "api"}, state.ServiceOptions{Git: &state.GitSource{Repository: "https://git.example.com/acme/shop"}}); err != nil {
		t.Fatal(err)
	}
	f.cp.statusWG.Wait()
	before := len(f.host.statuses)
	other := "glpat-other"
	if _, err := f.cp.SetSource(ctx, "gl", "", "api", state.GitSource{Repository: "https://git.example.com/acme/other"}, &other); err != nil {
		t.Fatal(err)
	}
	f.cp.statusWG.Wait()
	told := ""
	for _, s := range f.host.statuses[before:] {
		if strings.Contains(s, "Build #1 was not finished") {
			told += s
		}
	}
	if !strings.Contains(told, "/projects/acme%2Fshop/statuses/") || strings.Contains(told, "other/") {
		t.Errorf("told of the build that ended: %q of %q", told, f.host.statuses)
	}
	svc := f.service("gl", "api")
	// A git host may write its names in other letters.
	for repository, want := range map[string]string{"https://git.example.com/Acme/other.git": other, "https://git.example.com/acme/shop.git": ""} {
		if token, err := f.cp.store.GitToken(ctx, svc.ID, repository); err != nil || token != want {
			t.Errorf("token for %s: %q, %v", repository, token, err)
		}
	}
}

// Rolling back ends a commit's wait for CI, and its commit says so.
func TestRollbackTellsTheCommitThatWaited(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.gated("gh")
	f.cp.finishDeploy(ctx, f.service("gh", "api"), state.DeploySucceeded, "")
	if _, err := f.cp.Redeploy(ctx, "gh", "", "api"); err != nil {
		t.Fatal(err)
	}
	sha := ciSHA(1)
	f.checksAre(sha, "test=pending")
	f.push("gh", sha)
	if _, err := f.cp.Rollback(ctx, "gh", "", "api", 0); err != nil {
		t.Fatal(err)
	}
	f.cp.statusWG.Wait()
	if b := f.buildStatus("gh", 2); b.Status != state.BuildCanceled {
		t.Fatalf("build %s", b.Status)
	}
	last := ""
	for _, s := range f.host.statuses {
		if strings.Contains(s, sha) {
			last = s
		}
	}
	if !strings.Contains(last, "rolled back to deploy") || strings.Contains(last, `"pending"`) {
		t.Errorf("the commit's last status: %s", last)
	}
}

// The Owner's choice of an address stands, also when one that waited turns out
// to work a moment later.
func TestChosenAddressStays(t *testing.T) {
	ctx := t.Context()
	h := newCloudflare(t, "n1", "n2")
	h.dashboardAt("203-0-113-1.sslip.io", func(string) []string { return []string{"203.0.113.1"} }, func(r *http.Request) (*http.Response, error) {
		if _, err := h.UseAddress(ctx, "203-0-113-1.sslip.io"); err != nil {
			t.Error(err)
		}
		h.AddressCheckArrived(strings.TrimPrefix(r.URL.Path, AddressCheckPath))
		return answer(http.StatusNoContent), nil
	})
	if _, err := h.AddAddress(ctx, "panel.example.com"); err != nil {
		t.Fatal(err)
	}
	h.lookAtAddresses(ctx)
	if got := h.PublicURL(); strings.Contains(got, "panel.example.com") {
		t.Errorf("the main address is %s", got)
	}
}

// A mistake of DokForge's own in a copy ends that copy, not dokd.
func TestACopyThatPanicsFailed(t *testing.T) {
	cp := newControlPlane(t, time.Now)
	svc := state.Service{ID: "svc1", Project: "shop", Environment: "production", Name: "db"}
	if _, err := cp.startCopy(t.Context(), svc, "Dokploy", func(context.Context) (string, string) { panic("a mistake") }); err != nil {
		t.Fatal(err)
	}
	var end DataCopy
	waitFor(t, func() bool {
		cp.copies.mu.Lock()
		defer cp.copies.mu.Unlock()
		end = cp.copies.last[svc.ID]
		return end.Status != CopyRunning
	})
	if end.Status != CopyFailed || !strings.Contains(end.Message, "mistake") || end.FinishedAt == nil {
		t.Errorf("%+v", end)
	}
	if _, err := cp.startCopy(t.Context(), svc, "Dokploy", func(context.Context) (string, string) { return CopySucceeded, "" }); err != nil {
		t.Errorf("no other copy can begin: %v", err)
	}
}

// A folder of the server in a Compose file is a volume of a new app. One that
// has run without it, here in two copies, still takes the file.
func TestFoldersOfStacksThatAreThere(t *testing.T) {
	cp := newControlPlane(t, time.Now)
	ctx := t.Context()
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	put := func(content string) StackView {
		t.Helper()
		v, err := cp.PutStack(ctx, "shop", "", "app", StackRequest{Kind: state.StackCompose, Content: content})
		if err != nil || len(v.Failed) > 0 {
			t.Fatalf("%+v %v", v.Failed, err)
		}
		return v
	}
	volumes := func(name string) []workload.Volume {
		t.Helper()
		svc, err := cp.store.GetService(ctx, "shop", "", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc.Spec.Volumes
	}
	before := "services:\n  web:\n    image: a\n    deploy: {replicas: 2}\n"
	put(before)
	v := put(before + "    volumes: ['./data:/data']\n  new:\n    image: b\n    volumes: ['./data:/data']\n")
	if got := volumes("web"); len(got) != 0 {
		t.Errorf("the one that was there got %+v", got)
	}
	if svc, err := cp.store.GetService(ctx, "shop", "", "web"); err != nil || svc.Replicas != 2 {
		t.Errorf("it runs in %d copies, %v", svc.Replicas, err)
	}
	if got := volumes("new"); len(got) != 1 || got[0].Name != "data" || got[0].Path != "/data" {
		t.Errorf("the new one got %+v", got)
	}
	if w := strings.Join(v.Warnings, " "); !strings.Contains(w, "web: volume ./data:/data is a bind mount") || !strings.Contains(w, "Here it is a volume, data") {
		t.Errorf("warnings: %s", w)
	}
	// The volume stays when the folder gets another name.
	put(before + "  new:\n    image: b\n    volumes: ['./files:/data']\n")
	if got := volumes("new"); len(got) != 1 || got[0].Name != "data" {
		t.Errorf("after the folder was renamed it has %+v", got)
	}
}
