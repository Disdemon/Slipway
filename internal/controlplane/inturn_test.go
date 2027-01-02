package controlplane

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func commitOf(c string) string { return strings.Repeat(c, 40) }

// lastStatus is the last commit status sent for a commit.
func (h *fakeHost) lastStatus(commit string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range slices.Backward(h.statuses) {
		if strings.Contains(s, commit) {
			return s
		}
	}
	return ""
}

func TestTurns(t *testing.T) {
	var all turns
	done, ok := all.take(t.Context(), "a")
	if !ok {
		t.Fatal("the first did not get its turn")
	}
	other, ok := all.take(t.Context(), "b")
	if !ok {
		t.Fatal("another key waited")
	}
	other()
	short, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, ok := all.take(short, "a"); ok {
		t.Fatal("two at once")
	}
	got := make(chan func())
	go func() { next, _ := all.take(t.Context(), "a"); got <- next }()
	done()
	(<-got)()
	if len(all.busy) != 0 {
		t.Errorf("remembers %v", all.busy)
	}
}

func TestInOrder(t *testing.T) {
	var o inOrder
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[string][]int{}
	for i := range 200 {
		wg.Add(1)
		key := fmt.Sprint(i % 3)
		o.do(key, func() {
			defer wg.Done()
			mu.Lock()
			defer mu.Unlock()
			got[key] = append(got[key], i)
		})
	}
	wg.Wait()
	for key, is := range got {
		if !slices.IsSorted(is) {
			t.Errorf("%s: %v", key, is)
		}
	}
}

// Two pushes one after the other are delivered at once: whichever is handled
// first, the newer commit is what gets built.
func TestTwoPushesAtOnce(t *testing.T) {
	for _, first := range []string{"a", "b"} {
		t.Run("handled first: "+first, func(t *testing.T) {
			f := newWatchFixture(t)
			f.monorepo("gh", "https://github.com/acme/shop", "ghp_x")
			for _, n := range built {
				f.finish("gh", "", n, state.BuildSucceeded)
			}
			bodies := map[string]string{
				"a": pushBody("github", commitOf("1"), commitOf("a"), "First", "api/a.go", "web/b.go"),
				"b": pushBody("github", commitOf("a"), commitOf("b"), "Second", "api/a.go", "web/b.go"),
			}
			second := map[string]string{"a": "b", "b": "a"}[first]
			var once sync.Once
			var both sync.WaitGroup
			f.cp.resolveBranch = func(context.Context, string, string, string) (string, error) {
				at := f.head
				once.Do(func() {
					// The other one comes in while this one asks.
					both.Add(1)
					go func() { defer both.Done(); f.send("gh", "github", "push", bodies[second]) }()
					time.Sleep(50 * time.Millisecond)
				})
				return at, nil
			}
			f.head = commitOf("b")
			f.send("gh", "github", "push", bodies[first])
			both.Wait()
			for _, n := range built {
				if svc := f.service("gh", n); svc.Build.Commit != commitOf("b") {
					t.Errorf("%s: the newest build, #%d, is of %.4s", n, svc.Build.Number, svc.Build.Commit)
				}
			}
		})
	}
}

// The same push comes through two webhooks at once.
func TestSamePushTwiceAtOnce(t *testing.T) {
	f := newWatchFixture(t)
	f.one("gh", "")
	f.finish("gh", "", "api", state.BuildSucceeded)
	f.head = commitOf("a")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			f.send("gh", "github", "push", pushBody("github", commitOf("1"), commitOf("a"), "First", "a.go"))
		})
	}
	wg.Wait()
	builds, err := f.cp.ListBuilds(t.Context(), "gh", "", "api")
	if err != nil || len(builds) != 2 {
		t.Errorf("%d builds, want the first and one of the push: %v", len(builds), err)
	}
}

// A pull request is closed, or pushed to, while DokForge handles the push
// before that.
func TestPullRequestInOrder(t *testing.T) {
	for _, action := range []string{"closed", "synchronize"} {
		t.Run(action, func(t *testing.T) {
			f := newWatchFixture(t)
			f.one("gh", "ghp_x")
			ctx := context.Background()
			if _, err := f.cp.SetPreviewSettings(ctx, "gh", state.PreviewSettings{Domain: "preview.example.com"}); err != nil {
				t.Fatal(err)
			}
			send := func(action, sha string) {
				f.send("gh", "github", "pull_request", fmt.Sprintf(`{"action":%q,"number":7,"pull_request":{"title":"Cart",
					"html_url":"https://github.com/acme/shop/pull/7","user":{"login":"ada"},
					"head":{"ref":"cart","sha":%q,"repo":{"full_name":"acme/shop"}},"base":{"ref":"main","repo":{"full_name":"acme/shop"}}}}`, action, sha))
			}
			is := func(st, sha string) {
				f.host.set("/repos/acme/shop/pulls/7", fmt.Sprintf(`{"state":%q,"head":{"sha":%q}}`, st, sha))
			}
			is("open", commitOf("a"))
			var meanwhile sync.WaitGroup
			f.cp.github.HTTP = &http.Client{Transport: &onceDuring{path: "/commits/" + commitOf("a"), do: func() {
				meanwhile.Add(1)
				go func() {
					defer meanwhile.Done()
					if action == "closed" {
						is("closed", commitOf("a"))
						send(action, commitOf("a"))
					} else {
						is("open", commitOf("b"))
						send(action, commitOf("b"))
					}
				}()
				time.Sleep(50 * time.Millisecond)
			}}}
			send("synchronize", commitOf("a"))
			meanwhile.Wait()
			p, err := f.store.PreviewByPR(ctx, "gh", "acme/shop", 7)
			if action == "closed" && err == nil {
				t.Errorf("the closed pull request has preview %s", p.Label())
			}
			if action != "closed" && p.Commit != commitOf("b") {
				t.Errorf("the preview is at %.4s: %v", p.Commit, err)
			}
		})
	}
}

// onceDuring does something while the first request for a path is made.
type onceDuring struct {
	path string
	do   func()
	once sync.Once
}

func (d *onceDuring) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, d.path) {
		d.once.Do(d.do)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// A service is given an image while the source it had builds: the build ends,
// and what it made does not replace the image.
func TestImageInsteadOfSource(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.one("gh", "ghp_x")
	f.finish("gh", "", "api", state.BuildSucceeded)
	f.push("gh", commitOf("a"))
	before := f.service("gh", "api")
	if _, err := f.cp.PutService(ctx, "gh", "", workload.Spec{Name: "api", Image: "nginx:1.27"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	f.cp.statusWG.Wait()
	if n := f.builderHas(); n != 0 {
		t.Errorf("the builder still has %d builds", n)
	}
	if b := f.buildStatus("gh", before.Build.Number); b.Status != state.BuildCanceled || !strings.Contains(b.Message, "runs an image now") {
		t.Errorf("the build is %s: %s", b.Status, b.Message)
	}
	// An agent that was done by then says so all the same.
	if _, err := f.store.UpdateBuild(ctx, "n1", before.WorkloadName(), before.Build.Number,
		state.BuildUpdate{Status: state.BuildSucceeded, Variables: true}, f.now); err != nil {
		t.Fatal(err)
	}
	if svc := f.service("gh", "api"); svc.Spec.Image != "nginx:1.27" || svc.Git != nil {
		t.Errorf("runs %s, from %+v", svc.Spec.Image, svc.Git)
	}
}

// A commit whose build or deploy a newer one took the place of does not say
// that it is being built for ever.
func TestSupersededCommitsSaySo(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.one("gh", "ghp_x")
	f.finish("gh", "", "api", state.BuildSucceeded)
	f.cp.finishDeploy(ctx, f.service("gh", "api"), state.DeploySucceeded, "")
	f.push("gh", commitOf("a"))
	f.push("gh", commitOf("b"))
	if s := f.host.lastStatus(commitOf("a")); !strings.Contains(s, `"state":"success"`) || !strings.Contains(s, "superseded by build #3") {
		t.Errorf("after the next push the first commit says %s", s)
	}
	if s := f.host.lastStatus(commitOf("b")); !strings.Contains(s, `"state":"pending"`) {
		t.Errorf("the second says %s", s)
	}
	// Building the same commit again leaves it pending, not superseded.
	if _, err := f.cp.Build(ctx, "gh", "", "api", commitOf("b")); err != nil {
		t.Fatal(err)
	}
	f.cp.statusWG.Wait()
	if s := f.host.lastStatus(commitOf("b")); !strings.Contains(s, "Building as build #4") {
		t.Errorf("built again, it says %s", s)
	}
	// Its deploy is superseded by the next commit's before it is over.
	f.finish("gh", "", "api", state.BuildSucceeded)
	f.push("gh", commitOf("c"))
	svc := f.finish("gh", "", "api", state.BuildSucceeded)
	f.cp.finishDeploy(ctx, svc, state.DeploySucceeded, "")
	f.cp.statusWG.Wait()
	if s := f.host.lastStatus(commitOf("b")); !strings.Contains(s, "was superseded by deploy #") || !strings.Contains(s, `"state":"success"`) {
		t.Errorf("after the next deploy it says %s", s)
	}
	if s := f.host.lastStatus(commitOf("c")); !strings.Contains(s, "Deployed as deploy #") {
		t.Errorf("the third says %s", s)
	}
	// A restart during a deploy ends it, and runs the same build.
	f.push("gh", commitOf("d"))
	f.finish("gh", "", "api", state.BuildSucceeded)
	if _, err := f.cp.Redeploy(ctx, "gh", "", "api"); err != nil {
		t.Fatal(err)
	}
	f.cp.finishDeploy(ctx, f.service("gh", "api"), state.DeploySucceeded, "")
	f.cp.statusWG.Wait()
	if s := f.host.lastStatus(commitOf("d")); !strings.Contains(s, "Deployed as deploy #") {
		t.Errorf("the fourth says %s", s)
	}
}

// A service whose first build cannot be queued is not saved without it.
func TestServiceAndBuildTogether(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.one("gh", "")
	svc := f.service("gh", "api")
	f.finish("gh", "", "api", state.BuildSucceeded)
	if _, err := f.cp.SetBuilder(ctx, "n1", nil); err != nil {
		t.Fatal(err)
	}
	_, err := f.cp.PutService(ctx, "gh", "", workload.Spec{Name: "api"},
		state.ServiceOptions{Git: &state.GitSource{Repository: "https://github.com/acme/other"}})
	if err == nil || !strings.Contains(err.Error(), "no server builds images yet") {
		t.Fatalf("err %v", err)
	}
	if got := f.service("gh", "api"); got.Git.Repository != svc.Git.Repository {
		t.Errorf("it is built from %s now, though nothing built it", got.Git.Repository)
	}
}
