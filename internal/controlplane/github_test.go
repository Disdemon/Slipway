package controlplane

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
)

// fakeGitHub is the part of GitHub's API the GitHub App uses.
type fakeGitHub struct {
	t   *testing.T
	key *rsa.PrivateKey

	mu          sync.Mutex
	tokens      int // installation tokens made
	calls       []string
	deployments []string
	writes      bool // the app may push
	hook        string
	hookDown    bool
	// more answers what the rest does not, if it wants to.
	more func(w http.ResponseWriter, r *http.Request) bool
}

const (
	testAppToken  = "ghs_app"
	webhookSecret = "whsec"
)

func (g *fakeGitHub) serve() *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(g.handle))
	g.t.Cleanup(srv.Close)
	return srv
}

// checkJWT checks a token signed as the app.
func (g *fakeGitHub) checkJWT(r *http.Request) bool {
	jwt, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(jwt, ".")
	if !ok || len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&g.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss string `json:"iss"`
	}
	return json.Unmarshal(claims, &c) == nil && c.Iss == "77"
}

func (g *fakeGitHub) handle(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := r.URL.Path
	g.calls = append(g.calls, r.Method+" "+path)
	app := r.Header.Get("Authorization") == "Bearer "+testAppToken
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == http.MethodPost && path == "/app-manifests/good/conversions":
		der := x509.MarshalPKCS1PrivateKey(g.key)
		reply(http.StatusCreated, map[string]any{"id": 77, "slug": "dokforge-test", "name": "DokForge test",
			"html_url": "https://github.com/apps/dokforge-test", "client_id": "Iv1", "client_secret": "cs",
			"webhook_secret": webhookSecret, "owner": map[string]string{"login": "acme"},
			"pem": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}))})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app-manifests/"):
		reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
	case strings.HasPrefix(path, "/app/"):
		if !g.checkJWT(r) {
			reply(http.StatusUnauthorized, map[string]string{"message": "bad JWT"})
			return
		}
		switch {
		case r.Method == http.MethodGet && path == "/app/installations/5":
			reply(http.StatusOK, map[string]any{"id": 5, "account": map[string]string{"login": "Acme", "type": "Organization"},
				"repository_selection": "all"})
		case path == "/app/hook/config" && g.hookDown:
			reply(http.StatusBadGateway, map[string]string{"message": "Bad gateway"})
		case path == "/app/hook/config":
			if r.Method == http.MethodPatch {
				var in struct{ URL string }
				_ = json.NewDecoder(r.Body).Decode(&in)
				g.hook = in.URL
			}
			reply(http.StatusOK, map[string]string{"url": g.hook})
		case r.Method == http.MethodPost && path == "/app/installations/5/access_tokens":
			g.tokens++
			reply(http.StatusCreated, map[string]any{"token": testAppToken, "expires_at": time.Now().Add(time.Hour),
				"permissions": map[string]string{"contents": map[bool]string{true: "write", false: "read"}[g.writes]}})
		default:
			reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
		}
	case !app:
		g.t.Errorf("%s %s without the installation token", r.Method, path)
		reply(http.StatusUnauthorized, nil)
	case g.more != nil && g.more(w, r):
	case path == "/installation/repositories":
		reply(http.StatusOK, map[string]any{"repositories": []map[string]any{
			{"full_name": "acme/old", "clone_url": "https://github.com/acme/old.git", "default_branch": "master", "pushed_at": "2025-01-01T00:00:00Z"},
			{"full_name": "acme/shop", "clone_url": "https://github.com/acme/shop.git", "default_branch": "main", "private": true, "pushed_at": "2026-12-01T00:00:00Z"},
		}})
	case path == "/repos/acme/shop/collaborators/ada/permission":
		reply(http.StatusOK, map[string]string{"permission": "write"})
	case strings.HasSuffix(path, "/permission"):
		reply(http.StatusOK, map[string]string{"permission": "read"})
	case path == "/repos/acme/shop/deployments":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		g.deployments = append(g.deployments, fmt.Sprintf("create %v production=%v transient=%v", in["environment"], in["production_environment"], in["transient_environment"]))
		reply(http.StatusCreated, map[string]int{"id": 7})
	case strings.HasPrefix(path, "/repos/acme/shop/deployments/"):
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		g.deployments = append(g.deployments, fmt.Sprintf("%s %v %v", strings.TrimPrefix(path, "/repos/acme/shop/deployments/"), in["state"], in["environment_url"]))
		reply(http.StatusCreated, map[string]int{"id": 1})
	default: // commit statuses and comments
		reply(http.StatusCreated, map[string]int{"id": 100})
	}
}

func (g *fakeGitHub) takeDeployments() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.deployments
	g.deployments = nil
	return out
}

func sign(body string) string {
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestGitHubApp(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh := &fakeGitHub{t: t, key: key}
	api := gh.serve()
	store := statetest.Open(t)
	var resolvedWith []string
	newCP := func(publicURL string) *ControlPlane {
		cp, err := New(Config{
			DataDir:       t.TempDir(),
			Hosts:         []string{"127.0.0.1"},
			AgentEndpoint: "panel.example.com:7443",
			PublicURL:     publicURL,
			GitHubAPI:     api.URL,
			ResolveBranch: func(_ context.Context, _, _, token string) (string, error) {
				resolvedWith = append(resolvedWith, token)
				return "1111111111111111111111111111111111111111", nil
			},
			Logger: slog.New(slog.DiscardHandler),
			Now:    func() time.Time { return now },
		}, store)
		if err != nil {
			t.Fatal(err)
		}
		return cp
	}

	// Without a public URL GitHub cannot reach DokForge.
	if info, err := newCP("").GitHub(ctx); err != nil || info.Connected || !strings.Contains(info.Blocked, "--public-url") {
		t.Fatalf("no public URL: %+v %v", info, err)
	}
	cp := newCP("https://dok.example.com")

	// Making the app.
	form, err := cp.GitHubManifest(ctx, "https://dash.example.com", "acme", false)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(form.URL)
	st := u.Query().Get("state")
	if !strings.HasPrefix(form.URL, "https://github.com/organizations/acme/settings/apps/new?") || st == "" ||
		!strings.Contains(form.Manifest, `"url":"https://dok.example.com/hooks/github-app"`) ||
		!strings.Contains(form.Manifest, `"redirect_url":"https://dash.example.com/settings/github"`) {
		t.Fatalf("manifest form %+v", form)
	}
	for _, bad := range []string{"javascript:alert(1)", "https://dash.example.com/x", ""} {
		if _, err := cp.GitHubManifest(ctx, bad, "", false); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("origin %q: %v", bad, err)
		}
	}
	if _, err := cp.GitHubConnect(ctx, "good", "forged"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("connect with a forged state: %v", err)
	}
	info, err := cp.GitHubConnect(ctx, "good", st)
	if err != nil || !info.Connected || info.App.Slug != "dokforge-test" || info.InstallURL != "https://github.com/apps/dokforge-test/installations/new" {
		t.Fatalf("connect: %+v %v", info, err)
	}
	if _, err := cp.GitHubConnect(ctx, "good", st); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("a state works once: %v", err)
	}
	if _, err := cp.GitHubManifest(ctx, "https://dash.example.com", "", false); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("a second app: %v", err)
	}
	if b, _ := json.Marshal(info); strings.Contains(string(b), "PRIVATE KEY") || strings.Contains(string(b), webhookSecret) {
		t.Fatalf("the app's secrets leak: %s", b)
	}

	// Installing it; the installation is checked with GitHub.
	if _, err := cp.GitHubInstalled(ctx, 6); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("someone else's installation: %v", err)
	}
	if info, err = cp.GitHubInstalled(ctx, 5); err != nil || len(info.Installations) != 1 || info.Installations[0].Account != "Acme" {
		t.Fatalf("installed: %+v %v", info, err)
	}
	repos, err := cp.GitHubRepositories(ctx)
	if err != nil || len(repos) != 2 || repos[0].FullName != "acme/shop" || !repos[0].Private {
		t.Fatalf("repositories %+v %v", repos, err)
	}

	// A service from a private repository needs no token of its own.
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
	cp.statusWG.Wait()
	if len(resolvedWith) != 1 || resolvedWith[0] != testAppToken {
		t.Fatalf("branch resolved with %q", resolvedWith)
	}
	if d := gh.takeDeployments(); len(d) != 2 || d[0] != "create shop/web production=true transient=false" || d[1] != "7/statuses in_progress <nil>" {
		t.Fatalf("deployments %q", d)
	}
	if wh, err := cp.Webhook(ctx, "shop", "", "web"); err != nil || !wh.ViaApp {
		t.Fatalf("webhook %+v %v", wh, err)
	}
	jobs, err := store.ActiveBuilds(ctx, "n1")
	if err != nil || len(jobs) != 1 || !jobs[0].Private {
		t.Fatalf("the build should fetch a token: %+v %v", jobs, err)
	}
	if tok, repo, err := store.BuildToken(ctx, "n1", jobs[0].Workload, jobs[0].Number); err != nil || tok != "" {
		t.Fatalf("build token %q %v", tok, err)
	} else if tok, err := cp.gitToken(ctx, "", state.GitSource{Repository: repo}); err != nil || tok != testAppToken {
		t.Fatalf("the agent gets %q %v", tok, err)
	}

	// The build deploys, and the deployment gets the service's address.
	out, err := store.UpdateBuild(ctx, "n1", jobs[0].Workload, jobs[0].Number, state.BuildUpdate{Status: state.BuildSucceeded}, now)
	if err != nil || !out.Deployed || out.Build.GitHubDeployment != 7 {
		t.Fatalf("build %+v %v", out, err)
	}
	cp.deployCommitStatus(ctx, out.Service, out.Build.Deploy, state.DeploySucceeded, "", state.DeployOutcome{})
	cp.statusWG.Wait()
	if d := gh.takeDeployments(); len(d) != 1 || d[0] != "7/statuses success https://shop.com" {
		t.Fatalf("deployments %q", d)
	}

	// Pushes arrive through the app; the same push twice builds once.
	cp.resolveBranch = func(context.Context, string, string, string) (string, error) { return strings.Repeat("3", 40), nil }
	push := `{"ref":"refs/heads/main","after":"3333333333333333333333333333333333333333","repository":{"full_name":"Acme/Shop"},
		"head_commit":{"message":"Fix the cart\n\nmore"}}`
	if res := cp.GitHubAppHook(ctx, "push", "sha256=00", []byte(push)); res.Status != http.StatusUnauthorized {
		t.Fatalf("wrong signature: %+v", res)
	}
	res := cp.GitHubAppHook(ctx, "push", sign(push), []byte(push))
	if res.Status != http.StatusAccepted || res.Build != 2 {
		t.Fatalf("push: %+v", res)
	}
	if res := cp.GitHubAppHook(ctx, "push", sign(push), []byte(push)); res.Status != http.StatusAccepted || res.Build != 2 {
		t.Fatalf("the same push again: %+v", res)
	}
	if builds, _ := store.ListBuilds(ctx, "shop", "", "web", 10); len(builds) != 2 {
		t.Fatalf("%d builds", len(builds))
	}
	cp.statusWG.Wait()

	// Pull requests from forks get a preview only if their author can
	// write to the repository.
	if _, err := cp.SetPreviewSettings(ctx, "shop", state.PreviewSettings{Domain: "preview.example.com", TTLSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	pr := func(user string) HookResult {
		body := fmt.Sprintf(`{"action":"opened","number":12,"pull_request":{"title":"Add a cart","html_url":"https://github.com/acme/shop/pull/12",
			"user":{"login":%q},"head":{"ref":"cart","sha":"2222222222222222222222222222222222222222","repo":{"full_name":"%s/shop"}},
			"base":{"ref":"main","repo":{"full_name":"acme/shop"}}}}`, user, user)
		res := cp.GitHubAppHook(ctx, "pull_request", sign(body), []byte(body))
		cp.statusWG.Wait()
		return res
	}
	if res := pr("eve"); res.Status != http.StatusOK || !strings.Contains(res.Message, "eve cannot write to acme/shop") {
		t.Fatalf("fork by a reader: %+v", res)
	}
	if res := pr("ada"); res.Status != http.StatusAccepted || !strings.Contains(res.Message, "created preview") {
		t.Fatalf("fork by a writer: %+v", res)
	}
	if d := gh.takeDeployments(); len(d) == 0 || !strings.Contains(d[len(d)-2], "transient=true") {
		t.Fatalf("preview deployments %q", d)
	}

	// One installation token serves everything until it nears expiry.
	if gh.tokens != 1 {
		t.Fatalf("%d installation tokens", gh.tokens)
	}

	// Uninstalling and disconnecting.
	ev := `{"action":"deleted","installation":{"id":5,"account":{"login":"Acme"}}}`
	if res := cp.GitHubAppHook(ctx, "installation", sign(ev), []byte(ev)); res.Status != http.StatusOK {
		t.Fatalf("uninstall: %+v", res)
	}
	if wh, err := cp.Webhook(ctx, "shop", "", "web"); err != nil || wh.ViaApp {
		t.Fatalf("webhook after uninstalling %+v %v", wh, err)
	}
	if err := cp.GitHubDisconnect(ctx); err != nil {
		t.Fatal(err)
	}
	if info, err := cp.GitHub(ctx); err != nil || info.Connected {
		t.Fatalf("after disconnecting %+v %v", info, err)
	}
	if res := cp.GitHubAppHook(ctx, "push", sign(push), []byte(push)); res.Status != http.StatusNotFound {
		t.Fatalf("a delivery without an app: %+v", res)
	}
}
