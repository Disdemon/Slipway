package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// one makes a project with a service api built from acme/shop.
func (f *watchFixture) one(project, token string) {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.cp.CreateProject(ctx, project); err != nil {
		f.t.Fatal(err)
	}
	opts := state.ServiceOptions{Git: &state.GitSource{Repository: "https://github.com/acme/shop"}}
	if token != "" {
		opts.GitToken = &token
	}
	if _, err := f.cp.PutService(ctx, project, "", workload.Spec{Name: "api"}, opts); err != nil {
		f.t.Fatal(err)
	}
}

func TestCancelBuildTellsTheCommit(t *testing.T) {
	f := newWatchFixture(t)
	f.one("gh", "ghp_x")
	f.cp.statusWG.Wait()
	ctx := state.WithActor(context.Background(), state.Actor{Name: "ann@example.com"})
	b, err := f.cp.CancelBuild(ctx, "gh", "", "api", 1)
	f.cp.statusWG.Wait()
	if err != nil || b.Status != state.BuildCanceled || b.Message != "canceled by ann@example.com" {
		t.Fatalf("cancel: %+v %v", b, err)
	}
	f.host.mu.Lock()
	last := f.host.statuses[len(f.host.statuses)-1]
	f.host.mu.Unlock()
	if !strings.Contains(last, "Build #1 was canceled") || strings.Contains(last, "ann") {
		t.Errorf("the commit says %s", last)
	}
	if _, err := f.cp.CancelBuild(ctx, "gh", "", "api", 1); !errors.Is(err, state.ErrConflict) {
		t.Errorf("twice: %v", err)
	}
}

func TestBuildLimitReachesTheBuilder(t *testing.T) {
	f := newWatchFixture(t)
	f.one("gh", "")
	ctx := context.Background()
	builds := func() []*agentv1.Build {
		t.Helper()
		jobs, err := f.store.ActiveBuilds(ctx, "n1")
		if err != nil {
			t.Fatal(err)
		}
		return desiredState(state.Node{ID: "n1", Builder: &state.BuilderSettings{}}, nil, jobs, nil, "").GetBuilds()
	}
	if got := builds(); len(got) != 1 || got[0].GetTimeoutSeconds() != 3600 || got[0].GetStartCommand() {
		t.Fatalf("builds %+v", got)
	}
	if v, err := f.cp.SetBuildTimeout(ctx, "gh", "", "api", 2*time.Hour); err != nil || v.Git.TimeoutSeconds != 7200 {
		t.Fatalf("set: %+v %v", v.Git, err)
	}
	// A change that says nothing of the limit keeps it, and has it built with.
	if _, err := f.cp.PutService(ctx, "gh", "", workload.Spec{Name: "api", Command: []string{"npm", "start"}},
		state.ServiceOptions{Git: &state.GitSource{Repository: "https://github.com/acme/shop", Branch: "next"}}); err != nil {
		t.Fatal(err)
	}
	if got := builds(); len(got) != 1 || got[0].GetTimeoutSeconds() != 7200 || !got[0].GetStartCommand() {
		t.Fatalf("after a change, builds %+v", got)
	}
}

func TestSweepBuildsFailsThoseOfServersThatStayAway(t *testing.T) {
	f := newWatchFixture(t)
	f.one("gh", "ghp_x")
	ctx := context.Background()
	f.cp.started = f.now
	f.cp.sweepBuilds(ctx)
	if b := f.service("gh", "api").Build; b.Message != "" {
		t.Fatalf("just started: %+v", b)
	}
	f.now = f.now.Add(ReplicaFailover)
	f.cp.sweepBuilds(ctx)
	if b := f.service("gh", "api").Build; b.Status != state.BuildQueued || !strings.Contains(b.Message, "which is offline") {
		t.Fatalf("offline: %+v", b)
	}
	f.cp.statusWG.Wait()
	f.now = f.now.Add(state.BuildGiveUp)
	f.cp.sweepBuilds(ctx)
	f.cp.statusWG.Wait()
	if b := f.service("gh", "api").Build; b.Status != state.BuildFailed {
		t.Fatalf("a day later: %+v", b)
	}
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	if last := f.host.statuses[len(f.host.statuses)-1]; !strings.Contains(last, `"failure"`) {
		t.Errorf("the commit says %s", last)
	}
}

func TestLatePushes(t *testing.T) {
	f := newWatchFixture(t)
	f.one("gh", "")
	sha := func(c string) string { return strings.Repeat(c, 40) }
	a := pushBody("github", sha("1"), sha("a"), "First", "a.go")
	b := pushBody("github", sha("a"), sha("b"), "Second", "a.go")
	commit := func() string { return f.service("gh", "api").Build.Commit }

	f.deliver("gh", "github", "push", a)
	f.deliver("gh", "github", "push", b)
	// Re-sent from the host's page, after the newer one was built.
	if res := f.send("gh", "github", "push", a); res.Status != http.StatusOK || !strings.Contains(res.Message, "main is at bbbbbbbbbbbb by now") || commit() != sha("b") {
		t.Errorf("re-sent: %+v, builds %s", res, commit())
	}
	// The newest one again is no old news.
	f.finish("gh", "", "api", state.BuildFailed)
	if res := f.send("gh", "github", "push", b); res.Status != http.StatusAccepted {
		t.Errorf("the newest again: %+v", res)
	}

	// Two that arrive in the wrong order.
	f.head = sha("d")
	f.send("gh", "github", "push", pushBody("github", sha("c"), sha("d"), "Fourth", "a.go"))
	if f.send("gh", "github", "push", pushBody("github", sha("b"), sha("c"), "Third", "a.go")); commit() != sha("d") {
		t.Errorf("out of order: builds %s", commit())
	}

	// What a skipped push leaves unbuilt is built, however late it comes; but
	// not a second time.
	f.head = sha("f")
	f.send("gh", "github", "push", pushBody("github", sha("e"), sha("f"), "Notes [skip ci]", "a.go"))
	late := pushBody("github", sha("d"), sha("e"), "Fifth", "a.go")
	if res := f.send("gh", "github", "push", late); res.Status != http.StatusAccepted || commit() != sha("e") {
		t.Errorf("late, below a skipped one: %+v, builds %s", res, commit())
	}
	if res := f.send("gh", "github", "push", a); commit() != sha("e") {
		t.Errorf("an old one, below a skipped one: %+v, builds %s", res, commit())
	}

	// The host has not caught up with its own push.
	f.head = sha("f")
	if res := f.send("gh", "github", "push", pushBody("github", sha("f"), sha("9"), "Sixth", "a.go")); res.Status != http.StatusAccepted {
		t.Errorf("the host is behind: %+v", res)
	}
}

func TestLatePullRequests(t *testing.T) {
	f := newWatchFixture(t)
	f.one("gh", "ghp_x")
	ctx := context.Background()
	if _, err := f.cp.SetPreviewSettings(ctx, "gh", state.PreviewSettings{Domain: "preview.example.com"}); err != nil {
		t.Fatal(err)
	}
	old, newer := strings.Repeat("a", 40), strings.Repeat("b", 40)
	send := func(action, sha string) HookResult {
		t.Helper()
		return f.send("gh", "github", "pull_request", fmt.Sprintf(`{"action":%q,"number":7,"pull_request":{"title":"Cart",
			"html_url":"https://github.com/acme/shop/pull/7","user":{"login":"ada"},
			"head":{"ref":"cart","sha":%q,"repo":{"full_name":"acme/shop"}},"base":{"ref":"main","repo":{"full_name":"acme/shop"}}}}`, action, sha))
	}
	is := func(st, sha string) {
		f.host.set("/repos/acme/shop/pulls/7", fmt.Sprintf(`{"state":%q,"head":{"sha":%q}}`, st, sha))
	}
	is("open", newer)
	if res := send("synchronize", newer); res.Status != http.StatusAccepted {
		t.Fatalf("open: %+v", res)
	}
	if res := send("synchronize", old); res.Status != http.StatusOK || !strings.Contains(res.Message, "ignored") {
		t.Errorf("an older commit: %+v", res)
	}
	if p, err := f.store.PreviewByPR(ctx, "gh", "acme/shop", 7); err != nil || p.Commit != newer {
		t.Errorf("preview %+v %v", p, err)
	}
	is("closed", newer)
	if res := send("closed", newer); !strings.Contains(res.Message, "removed preview") {
		t.Fatalf("closed: %+v", res)
	}
	// What was sent before it was closed arrives now.
	if res := send("synchronize", newer); res.Status != http.StatusOK || !strings.Contains(res.Message, "is closed by now") {
		t.Errorf("after it was closed: %+v", res)
	}
	if _, err := f.store.PreviewByPR(ctx, "gh", "acme/shop", 7); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("the preview is back: %v", err)
	}
	// A host that does not answer leaves things as they were: acted on.
	f.host.mu.Lock()
	delete(f.host.answers, "/repos/acme/shop/pulls/7")
	f.host.mu.Unlock()
	if res := send("reopened", newer); res.Status != http.StatusAccepted {
		t.Errorf("no answer: %+v", res)
	}
}
