package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

func (f *fakeControlPlane) GitHub(context.Context) (controlplane.GitHubInfo, error) {
	return controlplane.GitHubInfo{Connected: f.ghConnected, Installations: []state.Installation{}}, nil
}

func (f *fakeControlPlane) GitHubManifest(_ context.Context, origin, org string, _ bool) (controlplane.GitHubManifestForm, error) {
	f.ghOrigin, f.ghOrg = origin, org
	return controlplane.GitHubManifestForm{URL: "https://github.com/settings/apps/new?state=s", Manifest: "{}"}, nil
}

func (f *fakeControlPlane) GitHubConnect(_ context.Context, code, st string) (controlplane.GitHubInfo, error) {
	if code != "c" || st != "s" {
		return controlplane.GitHubInfo{}, controlplane.ErrInvalidArgument
	}
	f.ghConnected = true
	return f.GitHub(context.Background())
}

func (f *fakeControlPlane) GitHubInstalled(_ context.Context, id int64) (controlplane.GitHubInfo, error) {
	f.ghInstalled = id
	return f.GitHub(context.Background())
}

func (f *fakeControlPlane) GitHubDisconnect(context.Context) error {
	f.ghConnected = false
	return nil
}

func (f *fakeControlPlane) GitHubRepositories(context.Context) ([]controlplane.GitHubRepository, error) {
	return []controlplane.GitHubRepository{{FullName: "acme/shop", URL: "https://github.com/acme/shop.git", DefaultBranch: "main"}}, nil
}

func (f *fakeControlPlane) GitHubAppHook(_ context.Context, event, signature string, body []byte) controlplane.HookResult {
	f.hooking.Lock()
	defer f.hooking.Unlock()
	f.hookEvent, f.hookSignature, f.hookBody = event, signature, string(body)
	return controlplane.HookResult{Status: http.StatusAccepted, Message: "queued"}
}

func TestGitHubRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPost, "/api/v1/github/manifest", `{"origin":"https://slipway.example.com","organization":"acme"}`)
	if rec.Code != http.StatusOK || f.ghOrigin != "https://slipway.example.com" || f.ghOrg != "acme" {
		t.Fatalf("manifest: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/github/connect", `{"code":"c","state":"wrong"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("connect with a wrong state: %d", rec.Code)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/github/connect", `{"code":"c","state":"s"}`)
	var info controlplane.GitHubInfo
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &info) != nil || !info.Connected {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/github/installations", `{"installation_id":0}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("install without an ID: %d", rec.Code)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/github/installations", `{"installation_id":42}`); rec.Code != http.StatusOK || f.ghInstalled != 42 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodGet, "/api/v1/github/repositories", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "acme/shop") {
		t.Fatalf("repositories: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodDelete, "/api/v1/github", ""); rec.Code != http.StatusNoContent || f.ghConnected {
		t.Fatalf("disconnect: %d", rec.Code)
	}
}

func TestGitHubRoutesNeedSignIn(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/github/repositories", nil)
	NewHandler(&fakeControlPlane{}, Options{Auth: newFakeAuth(), Log: slog.New(slog.DiscardHandler)}).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("repositories without signing in: %d", rec.Code)
	}
}

func TestGitHubAppHookOnHooksListener(t *testing.T) {
	f := &fakeControlPlane{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, controlplane.AppHookPath, strings.NewReader(`{"zen":"hi"}`))
	req.Header.Set("X-GitHub-Event", "ping")
	req.Header.Set("X-Hub-Signature-256", "sha256=00")
	NewHooksHandler(f, slog.New(slog.DiscardHandler)).ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || f.hookEvent != "ping" || f.hookSignature != "sha256=00" || f.hookBody != `{"zen":"hi"}` {
		t.Fatalf("app hook: %d %q %q %q", rec.Code, f.hookEvent, f.hookSignature, f.hookBody)
	}
}
