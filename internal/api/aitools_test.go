package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/auth"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeAuth) RegisterAITool(string, []string) (auth.AITool, error) { return auth.AITool{}, nil }

func (f *fakeAuth) CheckAISignIn(_ context.Context, r auth.AIRequest, origin string) (auth.AISignIn, error) {
	if r.ClientID == "bad" {
		return auth.AISignIn{}, &auth.OAuthError{Code: "invalid_client", Reason: "DokForge does not know this client_id"}
	}
	return auth.AISignIn{Tool: auth.AITool{Name: "Tool at " + origin}}, nil
}

func (f *fakeAuth) AnswerAISignIn(_ context.Context, u state.User, r auth.AIRequest, _ string, allow bool, spec auth.TokenSpec) (string, string, error) {
	f.spec = spec
	return "https://claude.ai/back?for=" + u.ID, "Claude", nil
}

func (f *fakeAuth) TradeAI(context.Context, auth.AITrade, string) (auth.AITokens, error) {
	return auth.AITokens{}, &auth.OAuthError{Code: "invalid_grant", Reason: "no"}
}

// Only a person in front of the dashboard lets a tool in, and the page that
// asks is told in words why a request is refused.
func TestConnectPage(t *testing.T) {
	f := newFakeAuth()
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: f})
	const check, answer = "/api/v1/auth/connect/check", "/api/v1/auth/connect"

	rec := browser(t, h, http.MethodPost, check, `{"client_id":"ok","redirect_uri":"","response_type":"","code_challenge":"","code_challenge_method":""}`, testCookie, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "http://dok.example.com") {
		t.Fatalf("check: %d %s", rec.Code, rec.Body)
	}
	if rec := browser(t, h, http.MethodPost, check, `{"client_id":"bad"}`, testCookie, true); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "does not know") {
		t.Fatalf("bad client: %d %s", rec.Code, rec.Body)
	}
	body := `{"request":{"client_id":"ok","state":"private"},"allow":true,"read_only":true}`
	if rec := browser(t, h, http.MethodPost, answer, body, testCookie, false); rec.Code != http.StatusForbidden {
		t.Fatalf("from another site: %d", rec.Code)
	}
	if rec := browser(t, h, http.MethodPost, answer, body, "", true); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, answer, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	if h.ServeHTTP(rec, req); rec.Code != http.StatusForbidden {
		t.Fatalf("with a token: %d %s", rec.Code, rec.Body)
	}
	rec = browser(t, h, http.MethodPost, answer, body, testCookie, true)
	var out map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["redirect"] != "https://claude.ai/back?for="+owner.ID || !f.spec.ReadOnly {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body)
	}
}

func TestOAuthAnswers(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: newFakeAuth(), UI: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) })})
	if rec := browser(t, h, http.MethodGet, "/.well-known/openid-configuration", "", "", false); rec.Code != http.StatusNotFound {
		t.Errorf("a path nobody serves: %d", rec.Code)
	}
	if rec := browser(t, h, http.MethodPost, "/oauth/token", `{}`, "", false); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
		t.Errorf("not a form: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader("grant_type=refresh_token"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	if h.ServeHTTP(rec, req); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_grant"`) {
		t.Errorf("a key that does not work: %d %s", rec.Code, rec.Body)
	}
}
