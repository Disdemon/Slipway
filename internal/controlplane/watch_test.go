package controlplane

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/state/statetest"
	"github.com/Disdemon/Slipway/internal/workload"
)

// fakeHost answers GitHub's and Bitbucket's APIs by path, and records the
// commit statuses it is given.
type fakeHost struct {
	mu       sync.Mutex
	answers  map[string]string
	statuses []string
}

func (h *fakeHost) set(path, answer string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answers[path] = answer
}

func (h *fakeHost) serve(t *testing.T) *httptest.Server {
	h.answers = map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		path := r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && strings.Contains(path, "/statuses") {
			var body strings.Builder
			buf := make([]byte, 4096)
			for {
				n, err := r.Body.Read(buf)
				body.Write(buf[:n])
				if err != nil {
					break
				}
			}
			h.statuses = append(h.statuses, path+" "+body.String())
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
			return
		}
		if strings.Contains(path, "/comments") {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":9}`)
			return
		}
		if answer, ok := h.answers[path]; ok {
			fmt.Fprint(w, answer)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// skipStatuses counts the "Skipped" statuses sent so far for a context.
func (h *fakeHost) skipStatuses(context string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, s := range h.statuses {
		if strings.Contains(s, context+`"`) && strings.Contains(s, "Skipped: ") {
			n++
		}
	}
	return n
}

type watchFixture struct {
	t     *testing.T
	cp    *ControlPlane
	store *state.PostgresStore
	host  *fakeHost
	now   time.Time
}

func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	ctx := context.Background()
	f := &watchFixture{t: t, host: &fakeHost{}, now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	api := f.host.serve(t)
	f.store = statetest.Open(t)
	cp, err := New(Config{
		DataDir:       t.TempDir(),
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "panel.example.com:7443",
		GitHubAPI:     api.URL,
		ForgeAPI:      api.URL,
		ResolveBranch: func(context.Context, string, string, string) (string, error) { return strings.Repeat("1", 40), nil },
		Logger:        slog.New(slog.DiscardHandler),
		Now:           func() time.Time { return f.now },
	}, f.store)
	if err != nil {
		t.Fatal(err)
	}
	f.cp = cp
	if err := f.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: f.now,
		ExpiresAt: f.now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.EnrollNode(ctx, "tok", "s", f.now, state.Node{ID: "n1", EnrolledAt: f.now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	return f
}

// monorepo makes a project of three services built from one repository: api
// and web watch their folders, worker watches nothing.
func (f *watchFixture) monorepo(project, repository, token string) {
	f.t.Helper()
	ctx := context.Background()
	if _, err := f.cp.CreateProject(ctx, project); err != nil {
		f.t.Fatal(err)
	}
	for name, watch := range map[string][]string{"api": {"api/**", "!**/*.md"}, "web": {"web/**"}, "worker": nil} {
		opts := state.ServiceOptions{Git: &state.GitSource{Repository: repository, Watch: watch}}
		if token != "" {
			opts.GitToken = &token
		}
		if _, err := f.cp.PutService(ctx, project, "", workload.Spec{Name: name}, opts); err != nil {
			f.t.Fatal(err)
		}
	}
}

// finish reports a service's latest build as done.
func (f *watchFixture) finish(project, env, name string, status state.BuildStatus) state.Service {
	f.t.Helper()
	ctx := context.Background()
	svc, err := f.store.GetService(ctx, project, env, name)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.UpdateBuild(ctx, "n1", svc.WorkloadName(), svc.Build.Number, state.BuildUpdate{Status: status}, f.now); err != nil {
		f.t.Fatal(err)
	}
	svc, err = f.store.GetService(ctx, project, env, name)
	if err != nil {
		f.t.Fatal(err)
	}
	return svc
}

// deliver sends a delivery to the webhook of a project's api, signed or
// named as its host does.
func (f *watchFixture) deliver(project, provider, event, body string) HookResult {
	f.t.Helper()
	ctx := context.Background()
	wh, err := f.cp.Webhook(ctx, project, "", "api")
	if err != nil {
		f.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(wh.Secret))
	mac.Write([]byte(body))
	sig := hex.EncodeToString(mac.Sum(nil))
	h := http.Header{}
	switch provider {
	case "github":
		h.Set("X-GitHub-Event", event)
		h.Set("X-Hub-Signature-256", "sha256="+sig)
	case "gitlab":
		h.Set("X-Gitlab-Event", event)
		h.Set("X-Gitlab-Token", wh.Secret)
	case "gitea":
		h.Set("X-Gitea-Event", event)
		h.Set("X-Gitea-Signature", sig)
	case "bitbucket":
		h.Set("X-Event-Key", event)
		h.Set("X-Hub-Signature", "sha256="+sig)
	}
	res := f.cp.GitHook(ctx, strings.TrimPrefix(wh.Path, GitHooksPath), h, []byte(body))
	f.cp.statusWG.Wait()
	return res
}

// pushBody is a push of one commit, to main, changing the files given.
func pushBody(provider, before, after, message string, files ...string) string {
	list := make([]string, len(files))
	for i, name := range files {
		list[i] = fmt.Sprintf("%q", name)
	}
	modified := strings.Join(list, ",")
	switch provider {
	case "gitlab":
		return fmt.Sprintf(`{"object_kind":"push","ref":"refs/heads/main","before":%q,"after":%q,"checkout_sha":%q,"total_commits_count":1,
			"project":{"git_http_url":"https://gitlab.com/acme/shop.git"},
			"commits":[{"id":%q,"message":%q,"added":[],"modified":[%s],"removed":[]}]}`, before, after, after, after, message, modified)
	case "bitbucket":
		return fmt.Sprintf(`{"repository":{"full_name":"acme/shop"},"push":{"changes":[{
			"old":{"type":"branch","name":"main","target":{"hash":%q}},
			"new":{"type":"branch","name":"main","target":{"hash":%q,"message":%q}}}]}}`, before, after, message)
	}
	return fmt.Sprintf(`{"ref":"refs/heads/main","before":%q,"after":%q,"total_commits":1,
		"repository":{"full_name":"acme/shop","clone_url":"https://github.com/acme/shop.git"},
		"head_commit":{"id":%q,"message":%q},
		"commits":[{"id":%q,"added":[],"removed":[],"modified":[%s]}]}`, before, after, after, message, after, modified)
}

var built = []string{"api", "web", "worker"}

// builtBy lists the services a push built at commit.
func (f *watchFixture) builtBy(project, commit string) []string {
	f.t.Helper()
	var out []string
	for _, name := range built {
		svc, err := f.store.GetService(context.Background(), project, "", name)
		if err != nil {
			f.t.Fatal(err)
		}
		if svc.Build.Commit == commit {
			out = append(out, name)
		}
	}
	return out
}

func TestWatchPathsOnPush(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.monorepo("gh", "https://github.com/acme/shop", "")
	f.monorepo("gl", "https://gitlab.com/acme/shop", "")
	f.monorepo("gt", "https://codeberg.org/acme/shop", "")
	f.monorepo("bb", "https://bitbucket.org/acme/shop", "bbtoken")

	sha := func(n int) string { return fmt.Sprintf("%040x", 1000+n) }
	cases := []struct {
		name, project, provider, event, message string
		files                                   []string
		built                                   []string
		status                                  int
	}{
		{"only the api", "gh", "github", "push", "Fix a route", []string{"api/routes.go"}, []string{"api", "worker"}, 202},
		{"only docs of the api", "gh", "github", "push", "Docs", []string{"api/README.md"}, []string{"worker"}, 202},
		{"both", "gh", "github", "push", "Rename", []string{"web/a.ts", "api/a.go"}, []string{"api", "web", "worker"}, 202},
		{"a skip marker builds nothing", "gh", "github", "push", "Bump\n\n[skip ci]", []string{"api/a.go"}, nil, 200},
		{"gitlab", "gl", "gitlab", "Push Hook", "Restyle", []string{"web/app.css"}, []string{"web", "worker"}, 202},
		{"gitlab marker", "gl", "gitlab", "Push Hook", "wip [skip deploy]", []string{"web/app.css"}, nil, 200},
		{"gitea", "gt", "gitea", "push", "Fix a route", []string{"api/routes.go"}, []string{"api", "worker"}, 202},
		{"bitbucket asks what changed", "bb", "bitbucket", "repo:push", "Fix", nil, []string{"api", "worker"}, 202},
		{"bitbucket marker", "bb", "bitbucket", "repo:push", "x [no ci]", nil, nil, 200},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f.t = t
			before, after := sha(2*i), sha(2*i+1)
			f.host.set("/repositories/acme/shop/diffstat/"+after+".."+before, `{"values":[{"new":{"path":"api/a.go"},"old":{"path":"api/a.go"}}]}`)
			res := f.deliver(c.project, c.provider, c.event, pushBody(c.provider, before, after, c.message, c.files...))
			if res.Status != c.status {
				t.Fatalf("%d %s", res.Status, res.Message)
			}
			if got := f.builtBy(c.project, after); !slices.Equal(got, c.built) {
				t.Errorf("built %q, want %q: %s", got, c.built, res.Message)
			}
			for _, name := range built {
				skipped := fmt.Sprintf("skipped %s/%s: ", c.project, name)
				if want := !slices.Contains(c.built, name); strings.Contains(res.Message, skipped) != want {
					t.Errorf("message %q: skipping %s should be %v", res.Message, name, want)
				}
			}
		})
	}
	f.t = t

	// The commit says it was skipped, where Slipway can set a status.
	if n := f.host.skipStatuses("slipway/bb/web"); n != 2 {
		t.Errorf("%d skipped statuses for bb/web, want 2", n)
	}
	// The timeline says why.
	events, err := f.cp.Timeline(ctx, "gh", state.TimelineFilter{Service: "web", Since: f.now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	skips := 0
	for _, e := range events {
		if e.Kind == state.EventSkip && e.Status == "skipped" && strings.Contains(e.Message, "no watched files changed") {
			skips++
		}
	}
	if skips != 2 {
		t.Errorf("%d watch skips on gh/web's timeline, want 2: %+v", skips, events)
	}

	// A force push can drop changes without naming them: everything builds.
	forced := strings.Replace(pushBody("github", sha(90), sha(91), "Rewrite", "api/a.go"), `"ref"`, `"forced":true,"ref"`, 1)
	if res := f.deliver("gh", "github", "push", forced); !slices.Equal(f.builtBy("gh", sha(91)), built) {
		t.Errorf("force push: %s", res.Message)
	}
	// A service whose last build failed builds on the next push, whatever
	// it changed.
	f.finish("gh", "", "web", state.BuildFailed)
	if res := f.deliver("gh", "github", "push", pushBody("github", sha(91), sha(92), "api only", "api/a.go")); !slices.Equal(f.builtBy("gh", sha(92)), built) {
		t.Errorf("after a failed build: %s", res.Message)
	}

	// New watch paths apply from the next push, and build nothing.
	before, _ := f.store.GetService(ctx, "gh", "", "web")
	view, err := f.cp.SetWatch(ctx, "gh", "", "web", []string{"./site/"})
	if err != nil || !slices.Equal(view.Git.Watch, []string{"site/**"}) || view.Build.Number != before.Build.Number {
		t.Fatalf("set watch: %+v, %v", view.Git, err)
	}
	if res := f.deliver("gh", "github", "push", pushBody("github", sha(92), sha(93), "Site", "site/index.html")); !slices.Equal(f.builtBy("gh", sha(93)), []string{"web", "worker"}) {
		t.Errorf("after new paths: %s", res.Message)
	}
	events, err = f.cp.Timeline(ctx, "gh", state.TimelineFilter{Service: "web", Since: f.now.Add(-time.Hour), Before: f.now.Add(time.Hour)})
	if err != nil || !slices.ContainsFunc(events, func(e state.TimelineEvent) bool { return slices.Contains(e.Changes, "watch paths changed") }) {
		t.Errorf("the change of watch paths is not on the timeline: %+v, %v", events, err)
	}
	if _, err := f.cp.SetWatch(ctx, "gh", "", "web", []string{"../x"}); err == nil {
		t.Error("a path outside the repository was accepted")
	}
}

func TestWatchPathsOnPreviews(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.monorepo("shop", "https://github.com/acme/shop", "ghp_x")
	base := map[string]string{}
	for _, name := range built {
		base[name] = f.finish("shop", "", name, state.BuildSucceeded).Spec.Image
		if base[name] == "" {
			t.Fatalf("%s has no image", name)
		}
	}
	if _, err := f.cp.SetPreviewSettings(ctx, "shop", state.PreviewSettings{Domain: "preview.example.com", TTLSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	// The worker has no watch paths, so drop it to see a pull request that
	// touches nothing.
	if err := f.cp.DeleteService(ctx, "shop", "", "worker"); err != nil {
		t.Fatal(err)
	}

	sha := func(c string) string { return strings.Repeat(c, 40) }
	files := func(pr int, names ...string) {
		list := make([]string, len(names))
		for i, n := range names {
			list[i] = fmt.Sprintf(`{"filename":%q}`, n)
		}
		f.host.set(fmt.Sprintf("/repos/acme/shop/pulls/%d/files", pr), "["+strings.Join(list, ",")+"]")
	}
	since := func(from, to string, names ...string) {
		list := make([]string, len(names))
		for i, n := range names {
			list[i] = fmt.Sprintf(`{"filename":%q}`, n)
		}
		f.host.set("/repos/acme/shop/compare/"+from+"..."+to, `{"status":"ahead","files":[`+strings.Join(list, ",")+`]}`)
	}
	pr := func(number int, action, head, message string) HookResult {
		f.host.set("/repos/acme/shop/commits/"+head, fmt.Sprintf(`{"commit":{"message":%q}}`, message))
		return f.deliver("shop", "github", "pull_request", fmt.Sprintf(`{"action":%q,"number":%d,"pull_request":{"title":"Cart",
			"html_url":"https://github.com/acme/shop/pull/%d","user":{"login":"ada"},
			"head":{"ref":"cart","sha":%q,"repo":{"full_name":"acme/shop"}},
			"base":{"ref":"main","repo":{"full_name":"acme/shop"}}}}`, action, number, number, head))
	}
	preview := func(name string) state.Service {
		svc, err := f.store.GetService(ctx, "shop", "pr-1", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}

	// A pull request that changes nothing watched gets no preview.
	files(2, "README.md")
	if res := pr(2, "opened", sha("2"), "Docs"); res.Status != http.StatusOK || !strings.Contains(res.Message, "no preview") {
		t.Fatalf("docs only: %d %s", res.Status, res.Message)
	}
	if p, _ := f.cp.ListPreviews(ctx, "shop"); len(p) != 0 {
		t.Fatalf("previews %+v", p)
	}

	// One that touches the api builds it; web runs production's image.
	files(1, "api/cart.go")
	if res := pr(1, "opened", sha("a"), "Cart"); res.Status != http.StatusAccepted || !strings.Contains(res.Message, "skipped web") {
		t.Fatalf("open: %d %s", res.Status, res.Message)
	}
	if api := preview("api"); api.Build.Commit != sha("a") || api.Build.Number != 1 {
		t.Fatalf("api: %+v", api.Build)
	}
	if web := preview("web"); web.Spec.Image != base["web"] || web.Build.Number != 0 || web.Git == nil || web.Git.Branch != "cart" {
		t.Fatalf("web: image %q build %+v", web.Spec.Image, web.Build)
	}
	if n := f.host.skipStatuses("slipway/shop/pr-1/web"); n != 1 {
		t.Errorf("%d skipped statuses for the preview's web", n)
	}
	apiImage := f.finish("shop", "pr-1", "api", state.BuildSucceeded).Spec.Image

	// Production moving on does not let the registry delete the image the
	// preview still runs.
	if _, err := f.cp.Build(ctx, "shop", "", "web", ""); err != nil {
		t.Fatal(err)
	}
	f.finish("shop", "", "web", state.BuildSucceeded)
	keep, err := f.store.RegistryKeep(ctx, "n1")
	if err != nil || !slices.Contains(keep, base["web"]) {
		t.Fatalf("registry keeps %q, %v: the preview runs %s", keep, err, base["web"])
	}

	// Commits that do not touch the api keep its image.
	since(sha("a"), sha("b"), "README.md")
	if res := pr(1, "synchronize", sha("b"), "Docs"); res.Status != http.StatusAccepted || !strings.Contains(res.Message, "skipped api, web") {
		t.Fatalf("docs push: %d %s", res.Status, res.Message)
	}
	if api := preview("api"); api.Build.Number != 1 || api.Spec.Image != apiImage {
		t.Fatalf("api kept: %q %+v", api.Spec.Image, api.Build)
	}
	// Commits since its last build that do touch it build it again, even
	// after a push that did not.
	since(sha("a"), sha("c"), "README.md", "api/cart.go")
	if res := pr(1, "synchronize", sha("c"), "Fix"); res.Status != http.StatusAccepted {
		t.Fatalf("api push: %d %s", res.Status, res.Message)
	}
	if api := preview("api"); api.Build.Commit != sha("c") || api.Build.Number != 2 {
		t.Fatalf("api again: %+v", api.Build)
	}

	// A head commit that says to skip leaves the preview at the last one.
	if res := pr(1, "synchronize", sha("d"), "wip [skip ci]"); res.Status != http.StatusOK || !strings.Contains(res.Message, "[skip ci]") {
		t.Fatalf("marker: %d %s", res.Status, res.Message)
	}
	if p, _ := f.cp.ListPreviews(ctx, "shop"); len(p) != 1 || p[0].Commit != sha("c") {
		t.Fatalf("preview moved: %+v", p)
	}

	// A request that no longer touches the api runs production's image of
	// it, and the build under way is canceled.
	files(1, "web/cart.ts")
	if res := pr(1, "synchronize", sha("e"), "Move it to web"); res.Status != http.StatusAccepted {
		t.Fatalf("revert: %d %s", res.Status, res.Message)
	}
	if api := preview("api"); api.Spec.Image != base["api"] || api.Build.Status != state.BuildCanceled {
		t.Fatalf("api back on production's: %q %+v", api.Spec.Image, api.Build)
	}
	if web := preview("web"); web.Build.Commit != sha("e") {
		t.Fatalf("web built: %+v", web.Build)
	}
}
