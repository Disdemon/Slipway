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

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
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

func (f *fakeControlPlane) GitHook(_ context.Context, id string, h http.Header, body []byte) controlplane.HookResult {
	f.hookEvent, f.hookSignature, f.hookBody = h.Get("X-GitHub-Event")+h.Get("X-Gitlab-Event"), h.Get("X-Hub-Signature-256")+h.Get("X-Gitlab-Token"), string(body)
	if id != "abc" {
		return controlplane.HookResult{Status: http.StatusNotFound, Message: "unknown webhook"}
	}
	return controlplane.HookResult{Status: http.StatusAccepted, Message: "queued build #2", Build: 2}
}

func (f *fakeControlPlane) GitConnectionHook(_ context.Context, id string, h http.Header, body []byte) controlplane.HookResult {
	f.hookEvent, f.hookSignature, f.hookBody = h.Get("X-Gitlab-Event"), h.Get("X-Gitlab-Token"), string(body)
	if id != "git_1" {
		return controlplane.HookResult{Status: http.StatusNotFound, Message: "unknown connection"}
	}
	return controlplane.HookResult{Status: http.StatusAccepted, Message: "queued"}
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
