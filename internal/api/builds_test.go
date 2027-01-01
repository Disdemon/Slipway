package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) Build(_ context.Context, project, env, name, commit string) (state.Build, error) {
	if project != "default" || name != "web" {
		return state.Build{}, controlplane.ErrNotFound
	}
	if commit == "bad" {
		return state.Build{}, fmt.Errorf("%w: commit must be a full SHA", controlplane.ErrInvalidArgument)
	}
	f.builtCommit = commit
	return state.Build{BuildSummary: state.BuildSummary{Number: 4, Status: state.BuildQueued, Commit: "abc"}, Trigger: state.TriggerManual}, nil
}

func (f *fakeControlPlane) ListBuilds(_ context.Context, project, env, name string) ([]state.Build, error) {
	if name != "web" {
		return nil, controlplane.ErrNotFound
	}
	return []state.Build{{BuildSummary: state.BuildSummary{Number: 1, Status: state.BuildSucceeded}}}, nil
}

func (f *fakeControlPlane) GetBuild(_ context.Context, project, env, name string, number int) (state.Build, error) {
	if number != 1 {
		return state.Build{}, fmt.Errorf("%w: no build #%d", controlplane.ErrNotFound, number)
	}
	return state.Build{BuildSummary: state.BuildSummary{Number: 1, Status: state.BuildSucceeded}, Log: "#1 DONE\n", LogSize: 8}, nil
}

func (f *fakeControlPlane) Webhook(_ context.Context, project, env, name string) (controlplane.WebhookInfo, error) {
	return controlplane.WebhookInfo{Path: "/hooks/github/abc", Secret: "s3cret", ContentType: "application/json", Events: []string{"push", "pull_request"}}, nil
}

func (f *fakeControlPlane) SetBuilder(_ context.Context, id string, settings *state.BuilderSettings) (controlplane.NodeStatus, error) {
	if id != "node-1" {
		return controlplane.NodeStatus{}, controlplane.ErrNotFound
	}
	f.builder, f.builderCalled = settings, true
	return controlplane.NodeStatus{Node: state.Node{ID: id, Builder: settings}}, nil
}

func (f *fakeControlPlane) PruneNode(_ context.Context, id string) (controlplane.Cleanup, error) {
	switch id {
	case "node-1":
		return controlplane.Cleanup{Trigger: "request", ImagesRemoved: 3, BytesFreed: 1 << 30}, nil
	case "node-2":
		return controlplane.Cleanup{}, fmt.Errorf("%w: the server is not connected", controlplane.ErrUnavailable)
	}
	return controlplane.Cleanup{}, controlplane.ErrNotFound
}

func (f *fakeControlPlane) NodeSystemOf(_ context.Context, id string) (controlplane.NodeSystemDetails, error) {
	return controlplane.NodeSystemDetails{NodeSystem: controlplane.NodeSystem{Name: "Ubuntu", Updates: 1}, Packages: []controlplane.SystemUpdate{{Name: "curl"}}}, nil
}

func (f *fakeControlPlane) CheckNodeUpdates(ctx context.Context, id string) (controlplane.NodeSystemDetails, error) {
	f.system = append(f.system, "check "+id)
	return f.NodeSystemOf(ctx, id)
}

func (f *fakeControlPlane) InstallNodeUpdates(ctx context.Context, id string, securityOnly, docker bool) (controlplane.NodeSystemDetails, error) {
	f.system = append(f.system, fmt.Sprintf("install %s security=%t docker=%t", id, securityOnly, docker))
	return f.NodeSystemOf(ctx, id)
}

func (f *fakeControlPlane) RestartNode(_ context.Context, id string) error {
	f.system = append(f.system, "restart "+id)
	return nil
}

func (f *fakeControlPlane) KnowsHook(context.Context, string, string) bool { return !f.noHooks }

func (f *fakeControlPlane) GitHook(_ context.Context, id string, h http.Header, body []byte) controlplane.HookResult {
	f.hooking.Lock()
	defer f.hooking.Unlock()
	f.hookEvent, f.hookSignature, f.hookBody = h.Get("X-GitHub-Event")+h.Get("X-Gitlab-Event"), h.Get("X-Hub-Signature-256")+h.Get("X-Gitlab-Token"), string(body)
	if id != "abc" {
		return controlplane.HookResult{Status: http.StatusNotFound, Message: "unknown webhook"}
	}
	return controlplane.HookResult{Status: http.StatusAccepted, Message: "queued build #2", Build: 2}
}

func (f *fakeControlPlane) GitConnectionHook(_ context.Context, id string, h http.Header, body []byte) controlplane.HookResult {
	f.hooking.Lock()
	defer f.hooking.Unlock()
	f.hookEvent, f.hookSignature, f.hookBody = h.Get("X-Gitlab-Event"), h.Get("X-Gitlab-Token"), string(body)
	if id != "git_1" {
		return controlplane.HookResult{Status: http.StatusNotFound, Message: "unknown connection"}
	}
	return controlplane.HookResult{Status: http.StatusAccepted, Message: "queued"}
}

func (f *fakeControlPlane) RegistryLogins(context.Context) (controlplane.RegistryLoginsView, error) {
	return controlplane.RegistryLoginsView{Logins: f.logins}, nil
}

func (f *fakeControlPlane) SaveRegistryLogin(_ context.Context, req controlplane.RegistryLoginRequest) (controlplane.RegistryLoginView, error) {
	if req.Password == "" {
		return controlplane.RegistryLoginView{}, fmt.Errorf("%w: the password or access token is needed", controlplane.ErrInvalidArgument)
	}
	l := controlplane.RegistryLoginView{Services: 2}
	l.ID, l.Address, l.Username, l.Password = "reg_1", req.Address, req.Username, req.Password
	f.logins = append(f.logins, l)
	return l, nil
}

func (f *fakeControlPlane) DeleteRegistryLogin(_ context.Context, id string) (string, error) {
	if id != "reg_1" || len(f.logins) == 0 {
		return "", controlplane.ErrNotFound
	}
	f.logins = nil
	return "ghcr.io/acme", nil
}

func (f *fakeControlPlane) GitConnections(context.Context) ([]controlplane.GitConnectionView, error) {
	return f.connections, nil
}

func (f *fakeControlPlane) AddGitConnection(_ context.Context, req controlplane.GitConnectionRequest) (controlplane.GitConnectionView, error) {
	if req.Token == "" {
		return controlplane.GitConnectionView{}, fmt.Errorf("%w: an access token is needed", controlplane.ErrInvalidArgument)
	}
	c := controlplane.GitConnectionView{}
	c.ID, c.Provider, c.BaseURL, c.Workspace, c.Token = "git_1", req.Provider, req.URL, req.Workspace, req.Token
	f.connections = append(f.connections, c)
	return c, nil
}

func (f *fakeControlPlane) DeleteGitConnection(_ context.Context, id string) error {
	if id != "git_1" || len(f.connections) == 0 {
		return controlplane.ErrNotFound
	}
	f.connections = nil
	return nil
}

func (f *fakeControlPlane) GitConnectionRepositories(_ context.Context, id string) ([]controlplane.GitHubRepository, error) {
	if id != "git_1" {
		return nil, controlplane.ErrNotFound
	}
	return []controlplane.GitHubRepository{{FullName: "acme/web", URL: "https://gitlab.com/acme/web.git"}}, nil
}

func TestRegistryLoginRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPost, "/api/v1/registries", `{"address":"ghcr.io/acme","username":"bot","password":"ghp_x"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "ghp_x") {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/registries", `{"address":"ghcr.io"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("no password: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/registries", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"address":"ghcr.io/acme","username":"bot"`) || strings.Contains(rec.Body.String(), "ghp_x") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/registries/reg_1", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/registries/reg_1", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete again: %d %s", rec.Code, rec.Body)
	}
}

func TestGitConnectionRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPost, "/api/v1/git/connections", `{"provider":"gitlab","token":"glpat-x"}`)
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "glpat") {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/git/connections", `{"provider":"gitlab"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("no token: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/git/connections", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"git_1"`) || strings.Contains(rec.Body.String(), "glpat") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/git/connections/git_1/repositories", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "acme/web") {
		t.Fatalf("repositories: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/git/connections/git_1", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/git/connections/git_1", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete again: %d", rec.Code)
	}

	// Deliveries from any host reach the hooks listener.
	h := NewHooksHandler(f, slog.New(slog.DiscardHandler))
	for path, want := range map[string]int{"/hooks/git/abc": http.StatusAccepted, "/hooks/git/connections/git_1": http.StatusAccepted,
		"/hooks/git/connections/nope": http.StatusNotFound} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"object_kind":"push"}`))
		req.Header.Set("X-Gitlab-Event", "Push Hook")
		req.Header.Set("X-Gitlab-Token", "s")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want || f.hookEvent != "Push Hook" || f.hookSignature != "s" {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestPutServiceFromGit(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPut, "/api/v1/projects/default/services/web",
		`{"git":{"repository":"https://github.com/acme/web","branch":"dev","dockerfile":"Dockerfile.prod","context":"app"},"git_token":"ghp_x"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if f.setGit == nil || f.setGit.Branch != "dev" || f.setGit.Context != "app" || f.setToken == nil || *f.setToken != "ghp_x" {
		t.Fatalf("git %+v token %v", f.setGit, f.setToken)
	}
	// No token in the body keeps the stored one.
	serve(t, f, http.MethodPut, "/api/v1/projects/default/services/web", `{"git":{"repository":"https://github.com/acme/web"}}`)
	if f.setToken != nil {
		t.Fatalf("token %q", *f.setToken)
	}
}

func TestBuilds(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPost, "/api/v1/projects/default/services/web/builds", "")
	if rec.Code != http.StatusCreated || f.builtCommit != "" || !strings.Contains(rec.Body.String(), `"trigger":"manual"`) {
		t.Fatalf("build: %d %s", rec.Code, rec.Body)
	}
	serve(t, f, http.MethodPost, "/api/v1/projects/default/services/web/builds", `{"commit":"abcd"}`)
	if f.builtCommit != "abcd" {
		t.Fatalf("commit %q", f.builtCommit)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/default/services/web/builds", `{"commit":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad commit: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/default/services/web/builds", `{"ref":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}

	rec = serve(t, f, http.MethodGet, "/api/v1/projects/default/services/web/builds", "")
	var list struct{ Builds []state.Build }
	if json.Unmarshal(rec.Body.Bytes(), &list); rec.Code != http.StatusOK || len(list.Builds) != 1 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/projects/default/services/web/builds/1", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"log":"#1 DONE\n"`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}
	for path, want := range map[string]int{
		"/api/v1/projects/default/services/web/builds/2":  http.StatusNotFound,
		"/api/v1/projects/default/services/web/builds/0":  http.StatusBadRequest,
		"/api/v1/projects/default/services/web/builds/x1": http.StatusBadRequest,
	} {
		if rec := serve(t, f, http.MethodGet, path, ""); rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/projects/default/services/web/webhook", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"secret":"s3cret"`) {
		t.Fatalf("webhook: %d %s", rec.Code, rec.Body)
	}
}

func TestBuilder(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPut, "/api/v1/nodes/node-1/builder", `{"cpu_millis":2000,"memory_bytes":4294967296}`)
	if rec.Code != http.StatusOK || f.builder == nil || f.builder.CPUMillis != 2000 || f.builder.MemoryBytes != 4<<30 {
		t.Fatalf("set: %d %s %+v", rec.Code, rec.Body, f.builder)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/nodes/node-1/builder", ""); rec.Code != http.StatusOK || f.builder == nil || f.builder.CPUMillis != 0 {
		t.Fatalf("defaults: %d %+v", rec.Code, f.builder)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/nodes/node-1/builder", `{"cpu_millis":-1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/nodes/node-1/builder", ""); rec.Code != http.StatusOK || f.builder != nil || !f.builderCalled {
		t.Fatalf("unset: %d %+v", rec.Code, f.builder)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/nodes/node-9/builder", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown node: %d", rec.Code)
	}
}

func TestPruneNode(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPost, "/api/v1/nodes/node-1/prune", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"images_removed":3`) || !strings.Contains(rec.Body.String(), `"bytes_freed":1073741824`) {
		t.Fatalf("prune: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/nodes/node-2/prune", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/nodes/node-9/prune", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown node: %d", rec.Code)
	}
}

func TestNodeSystem(t *testing.T) {
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodGet, "/api/v1/nodes/n1/system", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"packages":[{"name":"curl"`) {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct{ path, body, want string }{
		{"updates/check", "", "check n1"},
		{"updates/install", `{"security_only":true}`, "install n1 security=true docker=false"},
		{"updates/install", `{"docker":true}`, "install n1 security=false docker=true"},
		{"restart", "", "restart n1"},
	} {
		f.system = nil
		if rec := serve(t, f, http.MethodPost, "/api/v1/nodes/n1/"+c.path, c.body); rec.Code >= 300 || len(f.system) != 1 || f.system[0] != c.want {
			t.Errorf("%s %s: %d %s, asked for %q", c.path, c.body, rec.Code, rec.Body, f.system)
		}
	}
	f.system = nil
	if rec := serve(t, f, http.MethodPost, "/api/v1/nodes/n1/updates/install", `{"everything":true}`); rec.Code != http.StatusBadRequest || f.system != nil {
		t.Errorf("an unknown field: %d %q", rec.Code, f.system)
	}
}

func TestHooksHandlerServesOnlyHooks(t *testing.T) {
	f := &fakeControlPlane{}
	h := NewHooksHandler(f, slog.New(slog.DiscardHandler))
	req := httptest.NewRequest(http.MethodPost, "/hooks/github/abc", strings.NewReader(`{"ref":"x"}`))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", "sha256=00")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"build":2`) ||
		f.hookEvent != "push" || f.hookSignature != "sha256=00" || f.hookBody != `{"ref":"x"}` {
		t.Fatalf("hook: %d %s %+v", rec.Code, rec.Body, f)
	}
	for _, path := range []string{"/api/v1/services", "/api/v1/projects/default/services/web/webhook"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s on the hooks listener: %d", path, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/hooks/github/nope", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown hook: %d", rec.Code)
	}
}

func (f *fakeControlPlane) DeployNewest(_ context.Context, project, env, name, tag string) (controlplane.ServiceView, error) {
	f.links = append(f.links, "newest "+project+"/"+env+"/"+name+":"+tag)
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) DeployLink(context.Context, string, string, string) (controlplane.DeployLinkInfo, error) {
	return controlplane.DeployLinkInfo{Path: "/hooks/deploy/id/secret"}, nil
}

func (f *fakeControlPlane) NewDeployLink(context.Context, string, string, string) (controlplane.DeployLinkInfo, error) {
	return controlplane.DeployLinkInfo{Path: "/hooks/deploy/id/new"}, nil
}

func (f *fakeControlPlane) DeleteDeployLink(context.Context, string, string, string) error {
	return nil
}

func (f *fakeControlPlane) UseDeployLink(_ context.Context, id, secret, tag, _ string) controlplane.DeployLinkResult {
	f.links = append(f.links, "link "+id+"/"+secret+":"+tag)
	if secret != "secret" {
		return controlplane.DeployLinkResult{Status: http.StatusNotFound, Error: "no such link"}
	}
	if tag == "again" {
		return controlplane.DeployLinkResult{Status: http.StatusTooManyRequests, RetryAfter: 2 * time.Second, Error: "wait"}
	}
	return controlplane.DeployLinkResult{Status: http.StatusAccepted, Service: "web", Deploy: 2}
}

func TestDeployLinks(t *testing.T) {
	f := &fakeControlPlane{}
	h := NewHooksHandler(f, slog.New(slog.DiscardHandler))
	use := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(`{"any": "body"}`)))
		return rec
	}
	// Whatever opens the link does not deploy; only a POST does.
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodOptions} {
		if rec := use(m, "/hooks/deploy/id/secret"); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
			t.Errorf("%s: %d", m, rec.Code)
		}
	}
	if len(f.links) != 0 {
		t.Fatalf("used %v", f.links)
	}
	if rec := use(http.MethodPost, "/hooks/deploy/id/secret?tag=v2"); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"deploy":2`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := use(http.MethodPost, "/hooks/deploy/id/wrong"); rec.Code != http.StatusNotFound {
		t.Errorf("wrong secret: %d", rec.Code)
	}
	if rec := use(http.MethodPost, "/hooks/deploy/id/secret?tag=again"); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "3" {
		t.Errorf("too often: %d, retry after %s", rec.Code, rec.Header().Get("Retry-After"))
	}
	if f.links[0] != "link id/secret:v2" {
		t.Errorf("used %v", f.links)
	}

	const path = "/api/v1/projects/shop/services/web"
	if rec := serve(t, f, http.MethodPost, path+"/deploy-link", ""); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "/hooks/deploy/id/new") {
		t.Errorf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, path+"/deploy-link", ""); rec.Code != http.StatusNoContent {
		t.Errorf("delete: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPost, path+"/redeploy", `{"newest": true}`); rec.Code != http.StatusOK || f.links[len(f.links)-1] != "newest shop//web:" {
		t.Errorf("newest: %d %v", rec.Code, f.links)
	}
}
