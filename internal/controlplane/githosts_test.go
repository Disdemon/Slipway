package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
)

// fakeGitLab is a GitLab API that records what DokForge asks of it.
type fakeGitLab struct {
	mu    sync.Mutex
	calls []string
	hooks map[string]map[string]any
}

func (g *fakeGitLab) serve(t *testing.T) *httptest.Server {
	g.hooks = map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "glpat-x" {
			http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		path := r.URL.EscapedPath()
		g.mu.Lock()
		defer g.mu.Unlock()
		g.calls = append(g.calls, r.Method+" "+path)
		switch {
		case path == "/user":
			fmt.Fprint(w, `{"username":"dokforge-bot"}`)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/hooks"):
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/hooks"):
			g.hooks[path] = in
			fmt.Fprint(w, `{"id":77}`)
		case strings.Contains(path, "/statuses/"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(path, "/notes"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":5}`)
		case strings.Contains(path, "/members/all/42"):
			fmt.Fprint(w, `{"access_level":40}`)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (g *fakeGitLab) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.calls
	g.calls = nil
	return out
}

func gitlabDelivery(event, token string) http.Header {
	return http.Header{"X-Gitlab-Event": {event}, "X-Gitlab-Token": {token}}
}

func TestGitConnectionFlow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	gl := &fakeGitLab{}
	api := gl.serve(t)
	store := statetest.Open(t)
	cp, err := New(Config{
		DataDir:       t.TempDir(),
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "panel.example.com:7443",
		PublicURL:     "https://dok.example.com",
		ForgeAPI:      api.URL,
		ResolveBranch: func(context.Context, string, string, string) (string, error) {
			return "1111111111111111111111111111111111111111", nil
		},
		Logger: slog.New(slog.DiscardHandler),
		Now:    func() time.Time { return now },
	}, store)
	if err != nil {
		t.Fatal(err)
	}

	// A wrong token is refused before anything is saved.
	if _, err := cp.AddGitConnection(ctx, GitConnectionRequest{Provider: "gitlab", URL: "https://git.example.com/", Token: "nope"}); err == nil ||
		!strings.Contains(err.Error(), "refused the access token") {
		t.Fatalf("wrong token: %v", err)
	}
	c, err := cp.AddGitConnection(ctx, GitConnectionRequest{Provider: "gitlab", URL: "https://git.example.com/", Token: "glpat-x"})
	if err != nil || c.Account != "dokforge-bot" || c.BaseURL != "https://git.example.com" || c.HookURL != "https://dok.example.com/hooks/git/connections/"+c.ID {
		t.Fatalf("connect: %+v %v", c, err)
	}
	if _, err := cp.AddGitConnection(ctx, GitConnectionRequest{Provider: "gitlab", URL: "https://git.example.com", Token: "glpat-x"}); err == nil {
		t.Fatal("the same host twice")
	}

	// A builder, and a shop whose web builds a private repository on the
	// host: DokForge adds its webhook, and builds with the connection's
	// token.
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
	repo := "https://git.example.com/acme/sub/shop.git"
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web"},
		state.ServiceOptions{Git: &state.GitSource{Repository: "https://git.example.com/acme/sub/shop"}, Domains: []state.Domain{{Host: "shop.com", Port: 3000}}}); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	calls := strings.Join(gl.take(), "\n")
	if !strings.Contains(calls, "POST /projects/acme%2Fsub%2Fshop/hooks") || !strings.Contains(calls, "POST /projects/acme%2Fsub%2Fshop/statuses/1111111111111111111111111111111111111111") {
		t.Fatalf("calls:\n%s", calls)
	}
	hook := gl.hooks["/projects/acme%2Fsub%2Fshop/hooks"]
	secret, _ := hook["token"].(string)
	if hook["url"] != c.HookURL || secret == "" || secret == c.WebhookSecret {
		t.Fatalf("hook %v", hook)
	}
	if wh, err := cp.Webhook(ctx, "shop", "", "web"); err != nil || !wh.ViaConnection || wh.Provider != "gitlab" || !strings.HasPrefix(wh.Path, GitHooksPath) {
		t.Fatalf("webhook %+v %v", wh, err)
	}
	jobs, err := store.ActiveBuilds(ctx, "n1")
	if err != nil || len(jobs) != 1 || !jobs[0].Private {
		t.Fatalf("builds %+v %v", jobs, err)
	}
	if token, err := cp.gitToken(ctx, "", state.GitSource{Repository: repo}); err != nil || token != "glpat-x" {
		t.Fatalf("token %q %v", token, err)
	}

	push := func(token, sha string) HookResult {
		cp.resolveBranch = func(context.Context, string, string, string) (string, error) { return sha, nil }
		body := fmt.Sprintf(`{"object_kind":"push","ref":"refs/heads/main","after":%q,"checkout_sha":%q,
			"project":{"git_http_url":"https://git.example.com/acme/sub/shop.git"},"commits":[{"id":%q,"message":"Add a cart"}]}`, sha, sha, sha)
		res := cp.GitConnectionHook(ctx, c.ID, gitlabDelivery("Push Hook", token), []byte(body))
		cp.statusWG.Wait()
		return res
	}
	if res := push("wrong", strings.Repeat("2", 40)); res.Status != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %+v", res)
	}
	// The connection's own secret signs no repository's deliveries.
	if res := push(c.WebhookSecret, strings.Repeat("2", 40)); res.Status != http.StatusUnauthorized {
		t.Fatalf("connection secret: %+v", res)
	}
	if res := cp.GitConnectionHook(ctx, c.ID, http.Header{"X-Gitea-Event": {"push"}}, []byte(`{}`)); res.Status != http.StatusUnauthorized {
		t.Fatalf("another host's delivery: %+v", res)
	}
	res := push(secret, strings.Repeat("2", 40))
	if res.Status != http.StatusAccepted || !strings.Contains(res.Message, "shop/web") {
		t.Fatalf("push: %+v", res)
	}
	if b, _ := store.GetBuild(ctx, "shop", "", "web", res.Build); b.Title != "Add a cart" || b.Commit != strings.Repeat("2", 40) {
		t.Fatalf("build %+v", b)
	}
	gl.take()

	// A merge request from a fork whose author can write gets a preview,
	// and a comment.
	if _, err := cp.SetPreviewSettings(ctx, "shop", state.PreviewSettings{Domain: "preview.example.com", TTLSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	mr := func(action string, author int, sha string) HookResult {
		body := fmt.Sprintf(`{"object_kind":"merge_request","user":{"username":"ada"},"object_attributes":{"iid":4,"action":%q,
			"title":"Cart","url":"https://git.example.com/acme/sub/shop/-/merge_requests/4","author_id":%d,"source_branch":"cart",
			"target_branch":"main","source_project_id":2,"target_project_id":1,"oldrev":"x","last_commit":{"id":%q},
			"source":{"git_http_url":"https://git.example.com/ada/shop.git"},
			"target":{"git_http_url":"https://git.example.com/acme/sub/shop.git","path_with_namespace":"acme/sub/shop"}}}`, action, author, sha)
		res := cp.GitConnectionHook(ctx, c.ID, gitlabDelivery("Merge Request Hook", secret), []byte(body))
		cp.statusWG.Wait()
		return res
	}
	if res := mr("open", 43, strings.Repeat("3", 40)); res.Status != http.StatusOK || !strings.Contains(res.Message, "cannot write") {
		t.Fatalf("untrusted fork: %+v", res)
	}
	if res := mr("open", 42, strings.Repeat("3", 40)); res.Status != http.StatusAccepted || !strings.Contains(res.Message, "created preview") {
		t.Fatalf("trusted fork: %+v", res)
	}
	calls = strings.Join(gl.take(), "\n")
	if !strings.Contains(calls, "POST /projects/acme%2Fsub%2Fshop/merge_requests/4/notes") {
		t.Fatalf("no comment:\n%s", calls)
	}
	if res := mr("merge", 42, strings.Repeat("3", 40)); res.Status != http.StatusOK || !strings.Contains(res.Message, "removed preview") {
		t.Fatalf("merged: %+v", res)
	}

	// Disconnecting removes the webhooks DokForge added.
	gl.take()
	if err := cp.DeleteGitConnection(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	cp.statusWG.Wait()
	if calls := gl.take(); len(calls) != 1 || calls[0] != "DELETE /projects/acme%2Fsub%2Fshop/hooks/77" {
		t.Fatalf("calls %q", calls)
	}
	if jobs, _ := store.ActiveBuilds(ctx, "n1"); len(jobs) == 0 || jobs[0].Private {
		t.Fatalf("a public build without the connection: %+v", jobs)
	}
}
