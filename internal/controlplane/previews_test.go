package controlplane

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
)

// commentRecorder is a GitHub API that records pull request comments and
// accepts commit statuses.
type commentRecorder struct {
	mu       sync.Mutex
	comments []string
}

func (c *commentRecorder) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghp_x" {
			t.Errorf("%s %s without the token", r.Method, r.URL.Path)
		}
		if strings.Contains(r.URL.Path, "/statuses/") {
			w.WriteHeader(http.StatusCreated)
			return
		}
		// The head commit's message, read for a skip marker.
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/commits/") {
			fmt.Fprint(w, `{"commit":{"message":"Add a cart"}}`)
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/") {
			fmt.Fprint(w, `{"state":"open"}`)
			return
		}
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		c.mu.Lock()
		c.comments = append(c.comments, r.Method+" "+r.URL.Path+"\n"+in["body"])
		c.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"id":100}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (c *commentRecorder) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.comments
	c.comments = nil
	return out
}

func TestPreviewsFromPullRequests(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	gh := &commentRecorder{}
	api := gh.serve(t)
	store := statetest.Open(t)
	cp, err := New(Config{
		DataDir:       t.TempDir(),
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "panel.example.com:7443",
		GitHubAPI:     api.URL,
		ResolveBranch: func(context.Context, string, string, string) (string, error) {
			return "1111111111111111111111111111111111111111", nil
		},
		Logger: slog.New(slog.DiscardHandler),
		Now:    clock,
	}, store)
	if err != nil {
		t.Fatal(err)
	}

	// One builder, and a shop whose web is built from acme/shop.
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	token := "ghp_x"
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Env: map[string]string{"API": "https://api.shop.com"}},
		state.ServiceOptions{Git: &state.GitSource{Repository: "https://github.com/acme/shop"}, GitToken: &token,
			Domains: []state.Domain{{Host: "shop.com", Port: 3000}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db", Image: "postgres:17", Volumes: []workload.Volume{{Name: "pg", Path: "/data"}}},
		state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	gh.take()

	wh, err := cp.Webhook(ctx, "shop", "", "web")
	if err != nil || len(wh.Events) != 2 || wh.Events[1] != "pull_request" {
		t.Fatalf("webhook = %+v, %v", wh, err)
	}
	hookID := strings.TrimPrefix(wh.Path, GitHooksPath)
	deliver := func(action, base, headRepo, sha string, merged bool) HookResult {
		t.Helper()
		body := fmt.Sprintf(`{"action":%q,"number":12,"pull_request":{"title":"Add a cart","html_url":"https://github.com/acme/shop/pull/12",
			"merged":%t,"user":{"login":"ada"},"head":{"ref":"cart","sha":%q,"repo":{"full_name":%q}},
			"base":{"ref":%q,"repo":{"full_name":"acme/shop"}}}}`, action, merged, sha, headRepo, base)
		mac := hmac.New(sha256.New, []byte(wh.Secret))
		mac.Write([]byte(body))
		res := cp.GitHook(ctx, hookID, githubDelivery("pull_request", "sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(body))
		cp.statusWG.Wait()
		return res
	}
	head := "2222222222222222222222222222222222222222"

	if res := deliver("opened", "main", "acme/shop", head, false); res.Status != http.StatusOK || !strings.Contains(res.Message, "previews are off") {
		t.Fatalf("previews off: %+v", res)
	}
	if _, err := cp.SetPreviewSettings(ctx, "shop", state.PreviewSettings{Domain: "preview.example.com", TTLSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ base, repo, want string }{
		{"develop", "acme/shop", "is into develop"},
		{"main", "eve/shop", "comes from a fork"},
	} {
		if res := deliver("opened", tc.base, tc.repo, head, false); res.Status != http.StatusOK || !strings.Contains(res.Message, tc.want) {
			t.Fatalf("%s from %s: %+v", tc.base, tc.repo, res)
		}
	}
	if res := deliver("labeled", "main", "acme/shop", head, false); !strings.HasPrefix(res.Message, "ignored") {
		t.Fatalf("labeled: %+v", res)
	}
	if got := gh.take(); len(got) != 0 {
		t.Fatalf("comments on ignored deliveries: %q", got)
	}

	res := deliver("opened", "main", "acme/shop", head, false)
	if res.Status != http.StatusAccepted || res.Message != "created preview shop/pr-12; building web" {
		t.Fatalf("opened: %+v", res)
	}
	comments := gh.take()
	if len(comments) != 1 || !strings.HasPrefix(comments[0], "POST /repos/acme/shop/issues/12/comments") ||
		!strings.Contains(comments[0], "https://web-shop-pr-12.preview.example.com") || !strings.Contains(comments[0], "| db | — |") {
		t.Fatalf("comment = %q", comments)
	}
	builds, err := cp.ListBuilds(ctx, "shop", "pr-12", "web")
	if err != nil || len(builds) != 1 || builds[0].Commit != head || builds[0].Trigger != state.TriggerPreview || builds[0].Source.Branch != "cart" {
		t.Fatalf("builds = %+v, %v", builds, err)
	}
	node, services, err := store.NodeServices(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	ds := desiredState(node, services, nil, nil, "")
	discard := map[string]bool{}
	for _, w := range ds.GetWorkloads() {
		discard[w.GetName()] = w.GetDiscardVolumes()
	}
	if !discard["shop-pr-12-db"] || discard["shop-db"] {
		t.Fatalf("discarded volumes = %v", discard)
	}

	// A push updates the preview and the same comment.
	advance(30 * time.Minute)
	res = deliver("synchronize", "main", "acme/shop", "3333333333333333333333333333333333333333", false)
	if res.Status != http.StatusAccepted || res.Message != "updated preview shop/pr-12; building web" {
		t.Fatalf("synchronize: %+v", res)
	}
	if comments := gh.take(); len(comments) != 1 || !strings.HasPrefix(comments[0], "PATCH /repos/acme/shop/issues/comments/100") ||
		!strings.Contains(comments[0], "333333333333") {
		t.Fatalf("comment = %q", comments)
	}

	// Merging removes it.
	if res := deliver("closed", "main", "acme/shop", head, true); res.Status != http.StatusOK || res.Message != "removed preview shop/pr-12" {
		t.Fatalf("closed: %+v", res)
	}
	if comments := gh.take(); len(comments) != 1 || !strings.Contains(comments[0], "removed: the pull request was merged") {
		t.Fatalf("comment = %q", comments)
	}
	if previews, _ := cp.ListPreviews(ctx, "shop"); len(previews) != 0 {
		t.Fatalf("previews = %+v", previews)
	}
	if res := deliver("closed", "main", "acme/shop", head, true); !strings.Contains(res.Message, "has no preview") {
		t.Fatalf("closed again: %+v", res)
	}

	// Expiry removes it too.
	deliver("reopened", "main", "acme/shop", head, false)
	if err := cp.SweepPreviews(ctx); err != nil {
		t.Fatal(err)
	}
	if previews, _ := cp.ListPreviews(ctx, "shop"); len(previews) != 1 {
		t.Fatalf("removed before it expired: %+v", previews)
	}
	advance(2 * time.Hour)
	if err := cp.SweepPreviews(ctx); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	if previews, _ := cp.ListPreviews(ctx, "shop"); len(previews) != 0 {
		t.Fatalf("not removed when it expired: %+v", previews)
	}

	// Turning previews off removes the ones left.
	deliver("reopened", "main", "acme/shop", head, false)
	p, err := cp.DisablePreviews(ctx, "shop")
	if err != nil || p.Previews != nil {
		t.Fatalf("disable = %+v, %v", p, err)
	}
	if previews, _ := cp.ListPreviews(ctx, "shop"); len(previews) != 0 {
		t.Fatalf("previews left = %+v", previews)
	}
	cp.statusWG.Wait()

	// What dokd did on its own is in the audit log.
	entries, err := cp.Audit(ctx, state.AuditFilter{Action: "preview.", Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range entries {
		if e.ActorKind != state.ActorSystem || e.Actor != "dokd" {
			t.Errorf("%s by %s %s", e.Action, e.ActorKind, e.Actor)
		}
		actions = append(actions, e.Action)
	}
	for _, want := range []string{"preview.create", "preview.update", "preview.remove", "preview.expire"} {
		if !slices.Contains(actions, want) {
			t.Errorf("no %s in %v", want, actions)
		}
	}

	// A project goes with its services and previews, but only when the
	// services are as many as agreed to, and nothing goes otherwise.
	if _, err := cp.SetPreviewSettings(ctx, "shop", state.PreviewSettings{Domain: "preview.example.com"}); err != nil {
		t.Fatal(err)
	}
	deliver("reopened", "main", "acme/shop", head, false)
	if err := cp.DeleteProject(ctx, "shop", 7); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("delete with the wrong number of services: %v", err)
	}
	if previews, _ := cp.ListPreviews(ctx, "shop"); len(previews) != 1 {
		t.Fatalf("a refused delete left %d previews", len(previews))
	}
	lasting := 0
	all, err := cp.ListServices(ctx, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range all {
		if !svc.Preview {
			lasting++
		}
	}
	if lasting == 0 || lasting == len(all) {
		t.Fatalf("%d of %d services are lasting", lasting, len(all))
	}
	if err := cp.DeleteProject(ctx, "shop", lasting); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	if _, err := cp.ListServices(ctx, "shop", ""); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("after deleting: %v", err)
	}
}

func TestEnvironmentsAndPushes(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	store := statetest.Open(t)
	cp, err := New(Config{
		DataDir:       t.TempDir(),
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "panel.example.com:7443",
		ResolveBranch: func(context.Context, string, string, string) (string, error) {
			return "1111111111111111111111111111111111111111", nil
		},
		Logger: slog.New(slog.DiscardHandler),
		Now:    func() time.Time { return now },
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db", Image: "postgres:17"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetEnv(ctx, "shop", "", "db", state.EnvChange{Secrets: map[string]*string{"PASSWORD": strPtr("s3cret")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Env: map[string]string{"DB": "${{db.DOKFORGE_PRIVATE_HOST}}"}},
		state.ServiceOptions{Git: &state.GitSource{Repository: "https://github.com/acme/shop"}}); err != nil {
		t.Fatal(err)
	}

	cp2, err := cp.CreateEnvironment(ctx, "shop", "staging", "production")
	if err != nil {
		t.Fatal(err)
	}
	if len(cp2.Services) != 2 || len(cp2.Building) != 1 || cp2.Building[0] != "web" || len(cp2.Notes) != 1 {
		t.Fatalf("copy = %+v", cp2)
	}
	staged, _ := cp.GetService(ctx, "shop", "staging", "web")
	if staged.Workload().Env["DB"] != "db.staging.shop.internal" || staged.Build.Number != 1 {
		t.Fatalf("staging web = %+v", staged)
	}

	wh, err := cp.Webhook(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	push := func(ref string) HookResult {
		t.Helper()
		cp.resolveBranch = func(context.Context, string, string, string) (string, error) { return strings.Repeat("3", 40), nil }
		body := fmt.Sprintf(`{"ref":%q,"after":"3333333333333333333333333333333333333333","head_commit":{"message":"Fix"}}`, ref)
		mac := hmac.New(sha256.New, []byte(wh.Secret))
		mac.Write([]byte(body))
		return cp.GitHook(ctx, strings.TrimPrefix(wh.Path, GitHooksPath), githubDelivery("push", "sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(body))
	}
	res := push("refs/heads/main")
	if res.Status != http.StatusAccepted || !strings.Contains(res.Message, "of shop/web") || !strings.Contains(res.Message, "of shop/staging/web") {
		t.Fatalf("push to main: %+v", res)
	}
	if res := push("refs/heads/develop"); res.Status != http.StatusOK || !strings.Contains(res.Message, "no service of shop builds develop") {
		t.Fatalf("push to develop: %+v", res)
	}

	if _, err := cp.DeleteEnvironment(ctx, "shop", "production", ""); err == nil {
		t.Fatal("removed production")
	}
	if _, err := cp.DeleteEnvironment(ctx, "shop", "staging", ""); err != nil {
		t.Fatal(err)
	}
	if res := push("refs/heads/main"); res.Status != http.StatusAccepted || strings.Contains(res.Message, "staging") {
		t.Fatalf("push after staging went: %+v", res)
	}
	entries, err := cp.Audit(ctx, state.AuditFilter{Action: "build.push"})
	if err != nil || len(entries) != 3 || entries[0].Target != "web" || !strings.Contains(string(entries[0].Details), `"branch":"main"`) {
		t.Fatalf("push entries %+v, %v", entries, err)
	}
	if err := cp.RemovePreview(ctx, "shop", "production", "x"); err == nil {
		t.Fatal("removed production as a preview")
	}
}

// A preview of a branch follows its pushes and goes with it, and one of an
// image runs it in the place of its app.
func TestPreviewsOfBranchesAndImages(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	store := statetest.Open(t)
	heads := map[string]string{"main": strings.Repeat("1", 40), "feature/gift-cards": strings.Repeat("2", 40)}
	digest := "sha256:" + strings.Repeat("ab", 32)
	cp, err := New(Config{
		DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443",
		ResolveBranch: func(_ context.Context, _, branch, _ string) (string, error) {
			if heads[branch] == "" {
				return "", errors.New("no such branch")
			}
			return heads[branch], nil
		},
		Branches: func(context.Context, string, string) ([]string, string, error) {
			return []string{"feature/gift-cards", "main"}, "main", nil
		},
		ImageDigest: func(_ context.Context, image string) (string, error) {
			if strings.HasSuffix(image, ":gone") {
				return "", registry.ErrNoImage
			}
			return digest, nil
		},
		Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web"}, state.ServiceOptions{
		Git: &state.GitSource{Repository: "https://github.com/acme/shop"}, Domains: []state.Domain{{Host: "shop.com", Port: 3000}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "api", Image: "acme/api:1"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	refused := func(of PreviewOf, want string) {
		t.Helper()
		if _, err := cp.CreatePreview(ctx, "shop", of); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v, want %q", of, err, want)
		}
	}
	refused(PreviewOf{Service: "web", Branch: "main"}, "previews are off")
	if _, err := cp.SetPreviewSettings(ctx, "shop", state.PreviewSettings{Domain: "preview.example.com", Max: 2}); err != nil {
		t.Fatal(err)
	}
	refused(PreviewOf{Service: "web"}, "name a branch or an image")
	refused(PreviewOf{Service: "web", Branch: "main", Image: "x"}, "name a branch or an image")
	refused(PreviewOf{Service: "web", Branch: "nope"}, "read branch nope")
	refused(PreviewOf{Service: "api", Branch: "main"}, "is not built from a repository")
	refused(PreviewOf{Service: "api", Image: "acme/api:gone"}, "no such image")
	if list, err := cp.Branches(ctx, "shop", "", "web"); err != nil || len(list.Branches) != 2 || list.Default != "main" {
		t.Errorf("branches %+v, %v", list, err)
	}

	made, err := cp.CreatePreview(ctx, "shop", PreviewOf{Service: "web", Branch: "feature/gift-cards"})
	if err != nil || !made.Created || made.Preview.Environment != "gift-cards" || !slices.Equal(made.Building, []string{"web"}) {
		t.Fatalf("made %+v, %v", made, err)
	}
	web, err := store.GetService(ctx, "shop", "gift-cards", "web")
	if err != nil || web.Domains[0].Host != "web-shop-gift-cards.preview.example.com" || web.Git.Branch != "feature/gift-cards" ||
		web.Spec.Env["DOKFORGE_PREVIEW"] != "true" || web.Spec.Env["DOKFORGE_PREVIEW_PR"] != "" {
		t.Fatalf("web %+v, %v", web, err)
	}
	// Asked again it starts its time over, and makes no second one.
	now = now.Add(time.Hour)
	if again, err := cp.CreatePreview(ctx, "shop", PreviewOf{Service: "web", Branch: "feature/gift-cards"}); err != nil || again.Created ||
		!again.Preview.ExpiresAt.After(made.Preview.ExpiresAt) || len(again.Building) != 0 {
		t.Fatalf("again %+v, %v", again, err)
	}

	push := func(branch, after string, deleted bool) HookResult {
		return cp.pushHook(ctx, "shop", "https://github.com/acme/shop.git", gitsource.Push{Ref: "refs/heads/" + branch, After: after, Deleted: deleted, Title: "Wrap it"})
	}
	next := strings.Repeat("3", 40)
	heads["feature/gift-cards"] = next
	if res := push("feature/gift-cards", next, false); res.Status != http.StatusAccepted || res.Message != "updated preview shop/gift-cards; building web" {
		t.Fatalf("push: %+v", res)
	}
	if res := push("feature/gift-cards", next, false); res.Status != http.StatusOK || !strings.Contains(res.Message, "already at") {
		t.Fatalf("the same push: %+v", res)
	}
	// An older one, re-sent.
	if res := push("feature/gift-cards", strings.Repeat("2", 40), false); res.Status != http.StatusOK || !strings.Contains(res.Message, "by now") {
		t.Fatalf("an older push: %+v", res)
	}
	if again, err := cp.CreatePreview(ctx, "shop", PreviewOf{Service: "web", Branch: "feature/gift-cards"}); err != nil || again.Preview.Title != "Wrap it" {
		t.Fatalf("asked again, it lost its title: %+v, %v", again.Preview, err)
	}
	if res := push("other", next, false); !strings.HasPrefix(res.Message, "ignored: no service") {
		t.Fatalf("another branch: %+v", res)
	}

	// An image runs in the place of a service built from git, too.
	image, err := cp.CreatePreview(ctx, "shop", PreviewOf{Service: "web", Image: "acme/web:2.0-rc1"})
	if err != nil || image.Preview.Environment != "web-2-0-rc1" || len(image.Building) != 0 {
		t.Fatalf("image %+v, %v", image, err)
	}
	web, err = store.GetService(ctx, "shop", "web-2-0-rc1", "web")
	if err != nil || web.Git != nil || web.Spec.Image != "acme/web:2.0-rc1" || web.Spec.Digest != digest {
		t.Fatalf("web %+v, %v", web, err)
	}
	if api, err := store.GetService(ctx, "shop", "web-2-0-rc1", "api"); err != nil || api.Spec.Image != "acme/api:1" {
		t.Fatalf("api %+v, %v", api, err)
	}
	refused(PreviewOf{Service: "api", Image: "acme/api:2"}, "its limit")

	if res := push("feature/gift-cards", strings.Repeat("0", 40), true); res.Status != http.StatusOK || res.Message != "removed preview shop/gift-cards" {
		t.Fatalf("deleted: %+v", res)
	}
	now = now.Add(30 * 24 * time.Hour)
	if err := cp.SweepPreviews(ctx); err != nil {
		t.Fatal(err)
	}
	if left, err := cp.ListPreviews(ctx, "shop"); err != nil || len(left) != 0 {
		t.Fatalf("left %+v, %v", left, err)
	}
}

func strPtr(s string) *string { return &s }

// githubDelivery is the headers of a GitHub webhook delivery.
func githubDelivery(event, signature string) http.Header {
	return http.Header{"X-Github-Event": {event}, "X-Hub-Signature-256": {signature}}
}
