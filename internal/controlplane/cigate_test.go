package controlplane

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// checksAre tells the fake GitHub what a commit's checks say. Each is
// name=state, a check run; status:name=state makes a commit status.
func (f *watchFixture) checksAre(sha string, checks ...string) {
	var statuses, runs []string
	for _, c := range checks {
		name, st, _ := strings.Cut(c, "=")
		if rest, ok := strings.CutPrefix(name, "status:"); ok {
			statuses = append(statuses, fmt.Sprintf(`{"context":%q,"state":%q,"target_url":"https://ci.example.com/%s"}`, rest, st, rest))
			continue
		}
		status, conclusion := "completed", st
		if st == "pending" {
			status, conclusion = "in_progress", ""
		}
		runs = append(runs, fmt.Sprintf(`{"name":%q,"status":%q,"conclusion":%q,"html_url":"https://github.com/acme/shop/runs/%s"}`, name, status, conclusion, name))
	}
	base := "/repos/acme/shop/commits/" + sha
	f.host.set(base+"/status", `{"statuses":[`+strings.Join(statuses, ",")+`]}`)
	f.host.set(base+"/check-runs", `{"check_runs":[`+strings.Join(runs, ",")+`]}`)
	f.host.set(base+"/check-suites", `{"check_suites":[]}`)
}

// gated makes a project with one service built from acme/shop that waits for
// CI, with an image already.
func (f *watchFixture) gated(project string) state.Service {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.cp.CreateProject(ctx, project); err != nil {
		f.t.Fatal(err)
	}
	token, on := "ghp_x", true
	// The least minimum wait, so passing tests need only settle.
	git := &state.GitSource{Repository: "https://github.com/acme/shop", WaitForCI: &on, CIMinWaitSeconds: 30}
	if _, err := f.cp.PutService(ctx, project, "", workload.Spec{Name: "api"}, state.ServiceOptions{Git: git, GitToken: &token}); err != nil {
		f.t.Fatal(err)
	}
	// The first build was asked for by hand, so it did not wait.
	svc := f.finish(project, "", "api", state.BuildSucceeded)
	if svc.Spec.Image == "" {
		f.t.Fatalf("no image: %+v", svc.Build)
	}
	return svc
}

// push delivers a push of commit sha to the api of project.
func (f *watchFixture) push(project, sha string) HookResult {
	f.t.Helper()
	return f.deliver(project, "github", "push", pushBody("github", strings.Repeat("1", 40), sha, "Change", "a.go"))
}

// sweep moves the clock on and looks at the waiting builds.
func (f *watchFixture) sweep(after time.Duration) {
	f.t.Helper()
	f.now = f.now.Add(after)
	if err := f.cp.SweepCI(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	f.cp.statusWG.Wait()
}

func (f *watchFixture) service(project, name string) state.Service {
	f.t.Helper()
	svc, err := f.store.GetService(context.Background(), project, "", name)
	if err != nil {
		f.t.Fatal(err)
	}
	return svc
}

func (f *watchFixture) buildStatus(project string, number int) state.Build {
	f.t.Helper()
	b, err := f.store.GetBuild(context.Background(), project, "", "api", number)
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

// sent counts the commit statuses sent with a state for a service.
func (h *fakeHost) sent(context, st string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, s := range h.statuses {
		if strings.Contains(s, `"context":"`+context+`"`) && strings.Contains(s, `"state":"`+st+`"`) {
			n++
		}
	}
	return n
}

func (f *watchFixture) builderHas() int {
	f.t.Helper()
	jobs, err := f.store.ActiveBuilds(context.Background(), "n1")
	if err != nil {
		f.t.Fatal(err)
	}
	return len(jobs)
}

func ciSHA(n int) string { return fmt.Sprintf("%040x", 7000+n) }

func TestWaitForCIThenDeploy(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	old := f.gated("gh")
	sha := ciSHA(1)
	// DokForge's own statuses never hold anything up.
	f.checksAre(sha, "test=pending", "status:dokforge/gh/api=pending", "status:lint=success")

	res := f.push("gh", sha)
	if res.Status != http.StatusAccepted || !strings.Contains(res.Message, "waiting for CI") {
		t.Fatalf("%d %s", res.Status, res.Message)
	}
	svc := f.service("gh", "api")
	if svc.Build.Status != state.BuildWaiting || svc.Build.Commit != sha || svc.Build.Number != 2 || f.builderHas() != 0 {
		t.Fatalf("held: %+v, %d at the builder", svc.Build, f.builderHas())
	}
	if f.host.sent("dokforge/gh/api", "pending") == 0 {
		t.Error("no pending status while waiting")
	}

	f.sweep(time.Second)
	b := f.buildStatus("gh", 2)
	if b.Status != state.BuildWaiting || !strings.Contains(b.Message, "1 of 2 checks passed; waiting for test") || b.CIURL != "https://github.com/acme/shop/runs/test" {
		t.Fatalf("pending: %+v", b)
	}

	f.checksAre(sha, "test=success", "status:lint=success", "optional=skipped", "status:dokforge/gh/api=pending")
	f.sweep(ciPoll)
	if b = f.buildStatus("gh", 2); b.Status != state.BuildWaiting || !strings.Contains(b.Message, "All 3 checks passed") {
		t.Fatalf("settling: %+v", b)
	}
	// One more check starts while it settles: it starts over.
	f.checksAre(sha, "test=success", "status:lint=success", "optional=skipped", "e2e=pending")
	f.sweep(ciSettle)
	if b = f.buildStatus("gh", 2); b.Status != state.BuildWaiting || !strings.Contains(b.Message, "waiting for e2e") {
		t.Fatalf("a late check: %+v", b)
	}
	f.checksAre(sha, "test=success", "status:lint=success", "optional=skipped", "e2e=success")
	f.sweep(ciPoll)
	f.sweep(ciSettle)
	b = f.buildStatus("gh", 2)
	if b.Status != state.BuildQueued || b.Message != "" || b.CIURL != "" || f.builderHas() != 1 {
		t.Fatalf("let through: %+v, %d at the builder", b, f.builderHas())
	}
	svc = f.finish("gh", "", "api", state.BuildSucceeded)
	if svc.Spec.Image == old.Spec.Image || svc.Deploy.Number != old.Deploy.Number+1 {
		t.Fatalf("not deployed: %+v", svc.Build)
	}
	if _, err := f.store.ListDeploys(ctx, "gh", "", "api", 5); err != nil {
		t.Fatal(err)
	}
}

func TestWaitForCIRefuses(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	old := f.gated("gh")

	refused := func(n int, message, url string) {
		t.Helper()
		svc := f.service("gh", "api")
		b := f.buildStatus("gh", svc.Build.Number)
		if b.Number != n || b.Status != state.BuildCIFailed || !strings.Contains(b.Message, message) || b.CIURL != url || svc.Build.CIURL != url {
			t.Fatalf("want #%d refused for %q at %q, got %+v", n, message, url, b)
		}
		if svc.Spec.Image != old.Spec.Image || svc.Deploy.Number != old.Deploy.Number || svc.Deploy.Status == state.DeployFailed || f.builderHas() != 0 {
			t.Fatalf("something was deployed or failed: %+v", svc.Deploy)
		}
	}

	f.checksAre(ciSHA(1), "test=failure", "lint=success")
	f.push("gh", ciSHA(1))
	f.sweep(time.Second)
	refused(2, "CI failed: test", "https://github.com/acme/shop/runs/test")
	if f.host.sent("dokforge/gh/api", "failure") != 1 {
		t.Error("the commit was not marked")
	}

	// A commit status counts as a check run does.
	f.checksAre(ciSHA(2), "status:ci/build=error")
	f.push("gh", ciSHA(2))
	f.sweep(time.Second)
	refused(3, "CI failed: ci/build", "https://ci.example.com/ci/build")

	// No check at all ends the wait long before the limit.
	f.checksAre(ciSHA(3))
	f.push("gh", ciSHA(3))
	f.sweep(time.Second)
	if b := f.buildStatus("gh", 4); b.Status != state.BuildWaiting || b.Message != "No checks reported yet" {
		t.Fatalf("%+v", b)
	}
	f.sweep(ciNoChecks)
	refused(4, "No CI checks were reported for this commit within 10m.", "")

	// Past the limit, CI that still runs is given up on.
	f.checksAre(ciSHA(4), "slow=pending")
	f.push("gh", ciSHA(4))
	f.sweep(time.Second)
	f.sweep(30 * time.Minute)
	if b := f.buildStatus("gh", 5); b.Status != state.BuildWaiting {
		t.Fatalf("%+v", b)
	}
	f.sweep(30 * time.Minute)
	refused(5, "CI did not finish within 1h: slow was still running", "https://github.com/acme/shop/runs/slow")

	// What cannot be read is not deployed either.
	f.push("gh", ciSHA(5)) // no answers for this commit
	f.sweep(time.Second)
	if b := f.buildStatus("gh", 6); b.Status != state.BuildWaiting || !strings.Contains(b.Message, "Could not read") {
		t.Fatalf("%+v", b)
	}
	f.sweep(time.Hour)
	refused(6, "could not be read within 1h", "")

	// A refused commit shows on the timeline, not as a failed deploy.
	events, err := f.cp.Timeline(ctx, "gh", state.TimelineFilter{Service: "api", Since: f.now.Add(-24 * time.Hour), Before: f.now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Status == "failed" {
			t.Errorf("counted as a failure: %+v", e)
		}
		if e.Kind == state.EventCI && e.Status == "ci_failed" {
			n++
		}
	}
	if n != 5 {
		t.Errorf("%d CI events on the timeline: %+v", n, events)
	}
	// And a push after it is built whatever it changes.
	if _, err := f.cp.SetWatch(ctx, "gh", "", "api", []string{"src/**"}); err != nil {
		t.Fatal(err)
	}
	f.push("gh", ciSHA(6))
	if svc := f.service("gh", "api"); svc.Build.Commit != ciSHA(6) || svc.Build.Status != state.BuildWaiting {
		t.Errorf("after a refused commit: %+v", svc.Build)
	}
}

func TestWaitForCINewerPush(t *testing.T) {
	f := newWatchFixture(t)
	old := f.gated("gh")
	f.checksAre(ciSHA(1), "test=success")
	f.checksAre(ciSHA(2), "test=pending")
	f.checksAre(ciSHA(3), "test=pending")

	f.push("gh", ciSHA(1))
	f.sweep(time.Second)
	f.sweep(ciSettle)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildQueued {
		t.Fatalf("%+v", b)
	}
	// A newer push that still waits leaves what passed alone.
	f.push("gh", ciSHA(2))
	if b := f.buildStatus("gh", 2); b.Status != state.BuildQueued {
		t.Fatalf("a build that passed CI was stopped: %+v", b)
	}
	// A newer one still replaces one still waiting.
	f.push("gh", ciSHA(3))
	if b := f.buildStatus("gh", 3); b.Status != state.BuildCanceled || b.Message != "superseded by build #4" {
		t.Fatalf("%+v", b)
	}
	// The same delivery twice queues one build.
	f.push("gh", ciSHA(3))
	if svc := f.service("gh", "api"); svc.Build.Number != 4 {
		t.Fatalf("%+v", svc.Build)
	}
	// The one that passed deploys although newer commits wait.
	out, err := f.store.UpdateBuild(context.Background(), "n1", old.WorkloadName(), 2,
		state.BuildUpdate{Status: state.BuildSucceeded}, f.now)
	if err != nil || !out.Deployed {
		t.Fatalf("not deployed: %q, %v", out.NotDeployed, err)
	}
	// And when the newest passes, it takes over.
	f.checksAre(ciSHA(3), "test=success")
	f.sweep(ciPoll)
	f.sweep(ciSettle)
	if b := f.buildStatus("gh", 4); b.Status != state.BuildQueued {
		t.Fatalf("%+v", b)
	}
}

func TestWaitForCIWebhookAndManual(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.gated("gh")
	sha := ciSHA(1)
	f.checksAre(sha, "test=pending")
	f.push("gh", sha)
	f.sweep(time.Second)

	body := fmt.Sprintf(`{"check_run":{"head_sha":%q},"repository":{"full_name":"acme/shop","clone_url":"https://github.com/acme/shop.git"}}`, sha)
	f.checksAre(sha, "test=success")
	res := f.deliver("gh", "github", "check_run", body)
	if res.Status != http.StatusAccepted {
		t.Fatalf("%d %s", res.Status, res.Message)
	}
	// Long before polling would, the delivery has it looked at.
	f.sweep(ciDebounce)
	if b := f.buildStatus("gh", 2); !strings.Contains(b.Message, "All 1 checks passed") {
		t.Fatalf("%+v", b)
	}
	// Its own status is no news.
	own := fmt.Sprintf(`{"sha":%q,"context":"dokforge/gh/api","repository":{"full_name":"acme/shop","clone_url":"https://github.com/acme/shop.git"}}`, sha)
	if res := f.deliver("gh", "github", "status", own); res.Status != http.StatusOK || !strings.Contains(res.Message, "own status") {
		t.Errorf("%d %s", res.Status, res.Message)
	}
	other := strings.Replace(body, sha, ciSHA(99), 1)
	if res := f.deliver("gh", "github", "check_run", other); res.Status != http.StatusOK {
		t.Errorf("%d %s", res.Status, res.Message)
	}

	// A build asked for by hand does not wait, and replaces the waiting one.
	b, err := f.cp.Build(ctx, "gh", "", "api", ciSHA(2))
	if err != nil || b.Status != state.BuildQueued {
		t.Fatalf("manual: %+v, %v", b, err)
	}
	if held := f.buildStatus("gh", 2); held.Status != state.BuildCanceled {
		t.Fatalf("%+v", held)
	}
	f.cp.statusWG.Wait()
}

func TestWaitForCITurnedOff(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.gated("gh")
	f.checksAre(ciSHA(1), "test=pending")
	f.push("gh", ciSHA(1))
	f.sweep(time.Second)

	view, err := f.cp.SetCIGate(ctx, "gh", "", "api", false, 0, 0)
	if err != nil || view.Git.Waits() {
		t.Fatalf("%+v, %v", view.Git, err)
	}
	f.sweep(0)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildQueued {
		t.Fatalf("%+v", b)
	}
	// Off, a push builds at once.
	f.push("gh", ciSHA(2))
	if svc := f.service("gh", "api"); svc.Build.Status != state.BuildQueued {
		t.Fatalf("%+v", svc.Build)
	}
	// On, with a limit; a change that says nothing of it keeps it.
	if view, err = f.cp.SetCIGate(ctx, "gh", "", "api", true, 20*time.Minute, 0); err != nil || view.Git.CITimeout() != 20*time.Minute {
		t.Fatalf("%+v, %v", view.Git, err)
	}
	again := &state.GitSource{Repository: "https://github.com/acme/shop"}
	view, err = f.cp.PutService(ctx, "gh", "", workload.Spec{Name: "api"}, state.ServiceOptions{Git: again})
	if err != nil || !view.Git.Waits() || view.Git.CITimeout() != 20*time.Minute {
		t.Fatalf("after a change without it: %+v, %v", view.Git, err)
	}
	if _, err := f.cp.SetCIGate(ctx, "gh", "", "api", true, time.Second, 0); err == nil {
		t.Error("a limit of a second was accepted")
	}
	events, err := f.cp.Timeline(ctx, "gh", state.TimelineFilter{Service: "api", Since: f.now.Add(-24 * time.Hour), Before: f.now.Add(time.Hour)})
	if err != nil || !slices.ContainsFunc(events, func(e state.TimelineEvent) bool { return slices.Contains(e.Changes, "waits for CI") }) {
		t.Errorf("the change is not on the timeline: %+v, %v", events, err)
	}
	f.cp.statusWG.Wait()
}

// A dokforge.toml applied because of a push builds a pushed commit, which
// waits as any other.
func TestWaitForCIOnPreviewsAndPushedFiles(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.gated("shop")
	if _, err := f.cp.SetPreviewSettings(ctx, "shop", state.PreviewSettings{Domain: "preview.example.com", TTLSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	sha := ciSHA(1)
	pr := fmt.Sprintf(`{"action":"opened","number":7,"pull_request":{"title":"Cart","head":{"ref":"cart","sha":%q,"repo":{"full_name":"acme/shop"}},
		"base":{"ref":"main","repo":{"full_name":"acme/shop"}},"user":{"login":"a"}}}`, sha)
	f.checksAre(sha, "test=pending")
	res := f.deliver("shop", "github", "pull_request", pr)
	if res.Status != http.StatusAccepted {
		t.Fatalf("%d %s", res.Status, res.Message)
	}
	preview, err := f.store.GetService(ctx, "shop", "pr-7", "api")
	if err != nil || preview.Build.Status != state.BuildWaiting {
		t.Fatalf("preview: %+v, %v", preview.Build, err)
	}
	f.checksAre(sha, "test=success")
	f.sweep(time.Second)
	f.sweep(ciSettle)
	preview, _ = f.store.GetService(ctx, "shop", "pr-7", "api")
	if preview.Build.Status != state.BuildQueued {
		t.Fatalf("preview let through: %+v", preview.Build)
	}

	// A service made by the file a push changed.
	f.host.set("/repos/acme/shop/contents/dokforge.toml", "")
	on := true
	git := &state.GitSource{Repository: "https://github.com/acme/shop", Context: "w", WaitForCI: &on}
	view, err := f.cp.PutService(fromPush(ctx), "shop", "", workload.Spec{Name: "web"}, state.ServiceOptions{Git: git})
	if err != nil || view.Build.Status != state.BuildWaiting {
		t.Fatalf("from a push: %+v, %v", view.Build, err)
	}
	// The same asked for by hand does not wait.
	view, err = f.cp.PutService(ctx, "shop", "", workload.Spec{Name: "worker"}, state.ServiceOptions{Git: git})
	if err != nil || view.Build.Status != state.BuildQueued {
		t.Fatalf("by hand: %+v, %v", view.Build, err)
	}
	f.cp.statusWG.Wait()
}

// A check from outside the host can appear after a quick one has passed, so
// passing is not believed until the minimum wait from the push is over.
func TestWaitForCIMinimumWait(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.gated("gh")
	if _, err := f.cp.SetCIGate(ctx, "gh", "", "api", true, 0, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	f.checksAre(ciSHA(1), "lint=success")
	f.push("gh", ciSHA(1))
	f.sweep(time.Second)
	f.sweep(ciSettle)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildWaiting || !strings.Contains(b.Message, "giving others 2m") {
		t.Fatalf("after only settling: %+v", b)
	}
	// The slow one shows up and is waited for.
	f.checksAre(ciSHA(1), "lint=success", "status:jenkins=pending")
	f.sweep(ciPoll)
	f.sweep(2 * time.Minute)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildWaiting || !strings.Contains(b.Message, "waiting for jenkins") {
		t.Fatalf("%+v", b)
	}
	// With the minimum over, only the settle is left.
	f.checksAre(ciSHA(1), "lint=success", "status:jenkins=success")
	f.sweep(ciPoll)
	f.sweep(ciSettle)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildQueued {
		t.Fatalf("%+v", b)
	}
	f.cp.statusWG.Wait()
}

// GitHub can leave an Actions suite queued with nothing in it when no workflow
// matches a push. It must not hold up a repository whose CI is elsewhere.
func TestWaitForCIEmptyActionsSuite(t *testing.T) {
	f := newWatchFixture(t)
	f.gated("gh")
	empty := `{"check_suites":[{"status":"queued","latest_check_runs_count":0,"app":{"slug":"github-actions","name":"GitHub Actions"}}]}`
	suites := func(sha string) { f.host.set("/repos/acme/shop/commits/"+sha+"/check-suites", empty) }

	f.checksAre(ciSHA(1), "status:ci=success")
	suites(ciSHA(1))
	f.push("gh", ciSHA(1))
	f.sweep(time.Second)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildWaiting || !strings.Contains(b.Message, "waiting for GitHub Actions") {
		t.Fatalf("at first: %+v", b)
	}
	f.sweep(ciEmptySuite)
	f.sweep(ciSettle)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildQueued {
		t.Fatalf("still held by an empty suite: %+v", b)
	}

	// Alone, it counts as no check at all.
	f.checksAre(ciSHA(2))
	suites(ciSHA(2))
	f.push("gh", ciSHA(2))
	f.sweep(time.Second)
	f.sweep(ciNoChecks)
	if b := f.buildStatus("gh", 3); b.Status != state.BuildCIFailed || !strings.Contains(b.Message, "No CI checks were reported") {
		t.Fatalf("%+v", b)
	}
	f.cp.statusWG.Wait()
}

// Only DokForge's own statuses are left out: its services', and those of
// previews since removed.
func TestWaitForCIOwnStatuses(t *testing.T) {
	f := newWatchFixture(t)
	f.gated("gh")
	f.checksAre(ciSHA(1), "status:ci=success", "status:dokforge/gh/api=pending",
		"status:dokforge/gh/pr-9/api=pending", "status:dokforge/tests=pending")
	f.push("gh", ciSHA(1))
	f.sweep(time.Second)
	if b := f.buildStatus("gh", 2); !strings.Contains(b.Message, "1 of 2 checks passed; waiting for dokforge/tests") {
		t.Fatalf("%+v", b)
	}
	f.cp.statusWG.Wait()
}

// Deliveries do not spend the few requests a host answers without a token.
func TestWaitForCIDeliveriesAreThrottled(t *testing.T) {
	f := newWatchFixture(t)
	f.gated("gh")
	f.checksAre(ciSHA(1), "test=pending")
	f.push("gh", ciSHA(1))
	f.sweep(time.Second)
	body := fmt.Sprintf(`{"check_run":{"head_sha":%q},"repository":{"full_name":"acme/shop","clone_url":"https://github.com/acme/shop.git"}}`, ciSHA(1))
	f.checksAre(ciSHA(1), "test=failure")
	f.deliver("gh", "github", "check_run", body)
	f.sweep(time.Second)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildWaiting {
		t.Fatalf("asked again at once: %+v", b)
	}
	f.sweep(ciDebounce)
	if b := f.buildStatus("gh", 2); b.Status != state.BuildCIFailed {
		t.Fatalf("%+v", b)
	}

	// Without a token, a delivery asks no sooner than polling does.
	key := ciKey("https://github.com/acme/shop", ciSHA(2))
	f.cp.ciLooked(key, true)
	if got, want := f.cp.ciNotBefore(key), f.now.Add(ciAnonymousPoll); !got.Equal(want) {
		t.Errorf("not before %s, want %s", got, want)
	}
	f.cp.statusWG.Wait()
}
