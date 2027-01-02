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
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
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
	// head is where the host says every branch is: where the last push that
	// was delivered put it, unless a test says otherwise.
	head     string
	handling sync.RWMutex // read while a webhook is handled
}

func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	ctx := context.Background()
	f := &watchFixture{t: t, host: &fakeHost{}, head: strings.Repeat("1", 40), now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	api := f.host.serve(t)
	f.store = statetest.Open(t)
	cp, err := New(Config{
		DataDir:       t.TempDir(),
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "panel.example.com:7443",
		GitHubAPI:     api.URL,
		ForgeAPI:      api.URL,
		ResolveBranch: func(context.Context, string, string, string) (string, error) { return f.head, nil },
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
	upd := state.BuildUpdate{Status: status, Variables: true}
	if _, err := f.store.UpdateBuild(ctx, "n1", svc.WorkloadName(), svc.Build.Number, upd, f.now); err != nil {
		f.t.Fatal(err)
	}
	svc, err = f.store.GetService(ctx, project, env, name)
	if err != nil {
		f.t.Fatal(err)
	}
	return svc
}

var pushedTo = regexp.MustCompile(`"(?:after|name":"main","target":\{"hash)":"([0-9a-f]{40})"`)

// deliver sends a delivery as it happens: a push has moved the branch.
func (f *watchFixture) deliver(project, provider, event, body string) HookResult {
	f.t.Helper()
	if m := pushedTo.FindAllStringSubmatch(body, -1); m != nil {
		f.head = m[len(m)-1][1]
	}
	return f.send(project, provider, event, body)
}

// send sends a delivery to the webhook of a project's api, signed or named as
// its host does.
func (f *watchFixture) send(project, provider, event, body string) HookResult {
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
	f.handling.RLock()
	res := f.cp.GitHook(ctx, strings.TrimPrefix(wh.Path, GitHooksPath), h, []byte(body))
	f.handling.RUnlock()
	// Only once no other one is being handled: that one may still add to what is
	// waited for here.
	f.handling.Lock()
	defer f.handling.Unlock()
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
	// Each push follows the commit the services were first built from.
	start := strings.Repeat("1", 40)
	sha := func(n int) string { return fmt.Sprintf("%040x", 1000+n) }
	cases := []struct {
		name, host, event, provider, message string
		files                                []string
		built                                []string
		status                               int
	}{
		{"only the api", "github.com", "push", "github", "Fix a route", []string{"api/routes.go"}, []string{"api", "worker"}, 202},
		{"only docs of the api", "github.com", "push", "github", "Docs", []string{"api/README.md"}, []string{"worker"}, 202},
		{"both", "github.com", "push", "github", "Rename", []string{"web/a.ts", "api/a.go"}, []string{"api", "web", "worker"}, 202},
		{"a skip marker builds nothing", "github.com", "push", "github", "Bump\n\n[skip ci]", []string{"api/a.go"}, nil, 200},
		{"gitlab", "gitlab.com", "Push Hook", "gitlab", "Restyle", []string{"web/app.css"}, []string{"web", "worker"}, 202},
		{"gitlab marker", "gitlab.com", "Push Hook", "gitlab", "wip [skip deploy]", []string{"web/app.css"}, nil, 200},
		{"gitea", "codeberg.org", "push", "gitea", "Fix a route", []string{"api/routes.go"}, []string{"api", "worker"}, 202},
		{"bitbucket asks what changed", "bitbucket.org", "repo:push", "bitbucket", "Fix", nil, []string{"api", "worker"}, 202},
		{"bitbucket marker", "bitbucket.org", "repo:push", "bitbucket", "x [no ci]", nil, nil, 200},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f.t = t
			project, after, token := fmt.Sprintf("p%d", i), sha(i), ""
			if c.provider == "bitbucket" {
				token = "bbtoken"
			}
			f.head = start
			f.monorepo(project, "https://"+c.host+"/acme/shop", token)
			f.host.set("/repositories/acme/shop/diffstat/"+after+".."+start, `{"values":[{"new":{"path":"api/a.go"},"old":{"path":"api/a.go"}}]}`)
			res := f.deliver(project, c.provider, c.event, pushBody(c.provider, start, after, c.message, c.files...))
			if res.Status != c.status {
				t.Fatalf("%d %s", res.Status, res.Message)
			}
			if got := f.builtBy(project, after); !slices.Equal(got, c.built) {
				t.Errorf("built %q, want %q: %s", got, c.built, res.Message)
			}
			marked := strings.Contains(c.message, "[")
			for _, name := range built {
				skipped := !slices.Contains(c.built, name)
				if strings.Contains(res.Message, fmt.Sprintf("skipped %s/%s: ", project, name)) != skipped {
					t.Errorf("message %q: skipping %s should be %v", res.Message, name, skipped)
				}
				// Only a skip the commit's content decided is marked
				// successful, where DokForge can set a status at all.
				want := 0
				if skipped && !marked && token != "" {
					want = 1
				}
				if n := f.host.skipStatuses("dokforge/" + project + "/" + name); n != want {
					t.Errorf("%d skipped statuses for %s, want %d", n, name, want)
				}
			}
		})
	}
	f.t = t

	// The timeline says why.
	skips := func(project, why string) int {
		events, err := f.cp.Timeline(ctx, project, state.TimelineFilter{Service: "web", Since: f.now.Add(-time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range events {
			if e.Kind == state.EventSkip && e.Status == "skipped" && strings.Contains(e.Message, why) {
				n++
			}
		}
		return n
	}
	if n := skips("p0", "no watched files changed"); n != 1 {
		t.Errorf("%d watch skips on p0/web's timeline", n)
	}
	if n := skips("p3", "[skip ci]"); n != 1 {
		t.Errorf("%d marker skips on p3/web's timeline", n)
	}
}

// commits is a repository's history, told to the fake GitHub API as the
// comparisons DokForge may ask for.
type commits struct {
	f     *watchFixture
	shas  []string
	files [][]string
}

// commit adds one on top, changing files.
func (c *commits) commit(files ...string) (before, after string) {
	before = c.shas[len(c.shas)-1]
	after = fmt.Sprintf("%040x", 5000+len(c.shas))
	c.shas, c.files = append(c.shas, after), append(c.files, files)
	for i, from := range c.shas[:len(c.shas)-1] {
		var changed []string
		for _, names := range c.files[i+1:] {
			for _, name := range names {
				changed = append(changed, fmt.Sprintf(`{"filename":%q}`, name))
			}
		}
		c.f.host.set("/repos/acme/shop/compare/"+from+"..."+after, `{"status":"ahead","files":[`+strings.Join(changed, ",")+`]}`)
	}
	return before, after
}

// A push is compared with what each service was last built from, so a change
// that was skipped, lost or not yet watched is still built.
func TestWatchPathsCompareWithTheLastBuild(t *testing.T) {
	f := newWatchFixture(t)
	f.monorepo("gh", "https://github.com/acme/shop", "")
	history := &commits{f: f, shas: []string{strings.Repeat("1", 40)}, files: [][]string{nil}}
	push := func(message string, before, after string, files []string, want ...string) {
		t.Helper()
		res := f.deliver("gh", "github", "push", pushBody("github", before, after, message, files...))
		if got := f.builtBy("gh", after); !slices.Equal(got, want) {
			t.Errorf("%s: built %q, want %q: %s", message, got, want, res.Message)
		}
	}

	// A change that was skipped by its marker is built with the next push.
	before, after := history.commit("api/x.go")
	push("Fix the api [skip ci]", before, after, []string{"api/x.go"})
	before, after = history.commit("README.md")
	push("Readme", before, after, []string{"README.md"}, "api", "worker")

	// So is one whose delivery never arrived.
	history.commit("web/app.ts")
	before, after = history.commit("NOTES.txt")
	push("Notes", before, after, []string{"NOTES.txt"}, "web", "worker")

	// And one made before the folder was watched.
	before, after = history.commit("libs/money.go")
	push("Money", before, after, []string{"libs/money.go"}, "worker")
	if _, err := f.cp.SetWatch(context.Background(), "gh", "", "api", []string{"api/**", "libs/**"}); err != nil {
		t.Fatal(err)
	}
	before, after = history.commit("CHANGES")
	push("Changes", before, after, []string{"CHANGES"}, "api", "worker")

	// A push straight after what a service built is read from its delivery,
	// which spares the api a comparison. web was built from an earlier
	// commit, and no comparison answers here, so it is built.
	before = after
	after = strings.Repeat("e", 40)
	push("Notes again", before, after, []string{"NOTES.txt"}, "web", "worker")

	// A force push can drop changes without naming them: everything builds.
	forced := strings.Replace(pushBody("github", after, strings.Repeat("f", 40), "Rewrite", "api/a.go"), `"ref"`, `"forced":true,"ref"`, 1)
	if res := f.deliver("gh", "github", "push", forced); !slices.Equal(f.builtBy("gh", strings.Repeat("f", 40)), built) {
		t.Errorf("force push: %s", res.Message)
	}
	// A service whose last build failed builds on the next push, whatever
	// it changed.
	f.finish("gh", "", "web", state.BuildFailed)
	res := f.deliver("gh", "github", "push", pushBody("github", strings.Repeat("f", 40), strings.Repeat("d", 40), "api only", "api/a.go"))
	if !slices.Equal(f.builtBy("gh", strings.Repeat("d", 40)), built) {
		t.Errorf("after a failed build: %s", res.Message)
	}

	// New watch paths apply from the next push, and build nothing.
	ctx := context.Background()
	old, _ := f.store.GetService(ctx, "gh", "", "web")
	view, err := f.cp.SetWatch(ctx, "gh", "", "web", []string{"./site/"})
	if err != nil || !slices.Equal(view.Git.Watch, []string{"site/**"}) || view.Build.Number != old.Build.Number {
		t.Fatalf("set watch: %+v, %v", view.Git, err)
	}
	events, err := f.cp.Timeline(ctx, "gh", state.TimelineFilter{Service: "web", Since: f.now.Add(-time.Hour), Before: f.now.Add(time.Hour)})
	if err != nil || !slices.ContainsFunc(events, func(e state.TimelineEvent) bool { return slices.Contains(e.Changes, "watch paths changed") }) {
		t.Errorf("the change of watch paths is not on the timeline: %+v, %v", events, err)
	}
	if _, err := f.cp.SetWatch(ctx, "gh", "", "web", []string{"../x"}); err == nil {
		t.Error("a path outside the repository was accepted")
	}
}

// A host that hangs up, or one whose API is slow, never leaves a delivery
// half done: what is not answered in time is built.
func TestWatchPathsDeadline(t *testing.T) {
	f := newWatchFixture(t)
	f.monorepo("gh", "https://github.com/acme/shop", "")
	old := changesTimeout
	changesTimeout = 200 * time.Millisecond
	t.Cleanup(func() { changesTimeout = old })
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	f.cp.github.API = slow.URL

	after := strings.Repeat("a", 40)
	f.head = after
	began := time.Now()
	wh, err := f.cp.Webhook(context.Background(), "gh", "", "api")
	if err != nil {
		t.Fatal(err)
	}
	body := pushBody("github", strings.Repeat("9", 40), after, "Fix", "api/a.go")
	mac := hmac.New(sha256.New, []byte(wh.Secret))
	mac.Write([]byte(body))
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	res := f.cp.GitHook(gone, strings.TrimPrefix(wh.Path, GitHooksPath),
		githubDelivery("push", "sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(body))
	if res.Status != http.StatusAccepted || !slices.Equal(f.builtBy("gh", after), built) {
		t.Errorf("%d %s", res.Status, res.Message)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the delivery took %s", took)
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
	if n := f.host.skipStatuses("dokforge/shop/pr-1/web"); n != 1 {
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

	// Removing production's api leaves the preview its image: the registry
	// keeps it, and servers know where to pull it from.
	if err := f.cp.DeleteService(ctx, "shop", "", "api"); err != nil {
		t.Fatal(err)
	}
	keep, err = f.store.RegistryKeep(ctx, "n1")
	if err != nil || !slices.Contains(keep, base["api"]) {
		t.Errorf("registry keeps %q, %v: the preview runs %s", keep, err, base["api"])
	}
	if from, err := f.store.BuildNodes(ctx, []string{base["api"]}); err != nil || from[base["api"]] != "n1" {
		t.Errorf("BuildNodes(%s) = %v, %v", base["api"], from, err)
	}
}

// A change to a build variable builds whatever the service watches, and a
// preview runs the base's image only where its builds would get the same
// values.
func TestWatchPathsWithBuildVariables(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	const repo = "https://github.com/acme/shop"
	f.monorepo("shop", repo, "ghp_x")
	if _, err := f.cp.PutService(ctx, "shop", "", workload.Spec{Name: "api"}, state.ServiceOptions{
		Git:     &state.GitSource{Repository: repo, Watch: []string{"api/**", "!**/*.md"}},
		Domains: []state.Domain{{Host: "api.example.com", Port: 8080}},
	}); err != nil {
		t.Fatal(err)
	}
	set := func(name string, ch state.EnvChange) {
		t.Helper()
		if _, err := f.cp.SetEnv(ctx, "shop", "", name, ch); err != nil {
			t.Fatal(err)
		}
	}
	token := "npm_123456"
	// web's build holds the api's address; api's holds nothing that differs
	// in a preview, and a secret a preview is not given.
	web := map[string]string{"API_URL": "https://api.example.com"}
	set("web", state.EnvChange{Env: web, Scopes: map[string]state.BuildScope{"API_URL": state.ScopeBuild}})
	set("api", state.EnvChange{Env: map[string]string{"MODE": "prod"}, Secrets: map[string]*string{"NPM_TOKEN": &token},
		Scopes: map[string]state.BuildScope{"MODE": state.ScopeBuild, "NPM_TOKEN": state.ScopeBuildOnly}})
	base := map[string]state.Service{}
	for _, name := range built {
		base[name] = f.finish("shop", "", name, state.BuildSucceeded)
	}

	// Not a push, so not filtered: the running commit is built again.
	web = map[string]string{"API_URL": "https://api.example.com", "FLAG": "1"}
	set("web", state.EnvChange{Env: web, Scopes: map[string]state.BuildScope{"FLAG": state.ScopeBuild}})
	again := f.finish("shop", "", "web", state.BuildSucceeded)
	if again.Build.Number != base["web"].Build.Number+1 || again.Build.Commit != base["web"].Build.Commit {
		t.Fatalf("web after a variable change: %+v, was %+v", again.Build, base["web"].Build)
	}

	if _, err := f.cp.SetPreviewSettings(ctx, "shop", state.PreviewSettings{Domain: "preview.example.com", TTLSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	// A pull request that touches neither folder.
	f.host.set("/repos/acme/shop/pulls/1/files", `[{"filename":"worker.go"}]`)
	sha := func(c string) string { return strings.Repeat(c, 40) }
	push := func(action, head string) HookResult {
		f.host.set("/repos/acme/shop/commits/"+head, `{"commit":{"message":"Work"}}`)
		return f.deliver("shop", "github", "pull_request", fmt.Sprintf(`{"action":%q,"number":1,"pull_request":{"title":"Work",
			"html_url":"https://github.com/acme/shop/pull/1","user":{"login":"ada"},
			"head":{"ref":"work","sha":%q,"repo":{"full_name":"acme/shop"}},
			"base":{"ref":"main","repo":{"full_name":"acme/shop"}}}}`, action, head))
	}
	preview := func(name string) state.Service {
		t.Helper()
		svc, err := f.store.GetService(ctx, "shop", "pr-1", name)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}

	res := push("opened", sha("a"))
	if res.Status != http.StatusAccepted || !strings.HasSuffix(res.Message, "skipped api: "+skippedUnchanged) {
		t.Fatalf("open: %d %s", res.Status, res.Message)
	}
	if api := preview("api"); api.Build.Number != 0 || api.Spec.Image != base["api"].Spec.Image {
		t.Fatalf("api runs production's image: %q %+v", api.Spec.Image, api.Build)
	}
	if w := preview("web"); w.Build.Number != 1 || w.Build.Commit != sha("a") {
		t.Fatalf("web built for the preview's api: %+v", w.Build)
	}
	if n := f.host.skipStatuses("dokforge/shop/pr-1/web"); n != 0 {
		t.Errorf("%d skipped statuses for a web that was built", n)
	}
	image := f.finish("shop", "pr-1", "web", state.BuildSucceeded).Spec.Image
	f.finish("shop", "pr-1", "worker", state.BuildSucceeded)

	// Another push leaves web the image it built.
	f.host.set("/repos/acme/shop/compare/"+sha("a")+"..."+sha("b"), `{"status":"ahead","files":[{"filename":"worker.go"}]}`)
	if res := push("synchronize", sha("b")); !strings.HasSuffix(res.Message, "skipped api, web: "+skippedUnchanged) {
		t.Fatalf("second push: %d %s", res.Status, res.Message)
	}
	if w := preview("web"); w.Build.Number != 1 || w.Spec.Image != image {
		t.Fatalf("web kept: %q %+v", w.Spec.Image, w.Build)
	}

	// Production's variables changing builds it again at the next push.
	web = map[string]string{"API_URL": "https://api.example.com", "FLAG": "2"}
	set("web", state.EnvChange{Env: web})
	f.finish("shop", "", "web", state.BuildSucceeded)
	f.host.set("/repos/acme/shop/compare/"+sha("a")+"..."+sha("c"), `{"status":"ahead","files":[{"filename":"worker.go"}]}`)
	if res := push("synchronize", sha("c")); !strings.HasSuffix(res.Message, "skipped api: "+skippedUnchanged) {
		t.Fatalf("after a variable change: %d %s", res.Status, res.Message)
	}
	if w := preview("web"); w.Build.Number != 2 || w.Build.Commit != sha("c") {
		t.Fatalf("web built with the new value: %+v", w.Build)
	}
}
