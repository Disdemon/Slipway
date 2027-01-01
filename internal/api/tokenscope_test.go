package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/auth"
	"github.com/Disdemon/DokForge/internal/state"
)

func TestScopedTokens(t *testing.T) {
	a := newFakeAuth()
	a.tokens = map[string]state.APIToken{
		"dok_readonly": {ID: "tok_r", Name: "agent", ReadOnly: true},
		"dok_shop":     {ID: "tok_s", Name: "shop agent", Projects: []string{"shop"}},
	}
	h := NewHandler(&fakeControlPlane{}, Options{Auth: a, Log: slog.New(slog.DiscardHandler)})
	call := func(token, method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, c := range []struct {
		token, method, path, body string
		want                      int
	}{
		// The owner's read-only token looks but changes nothing.
		{"dok_readonly", "GET", "/api/v1/projects/default/services", "", 200},
		{"dok_readonly", "POST", "/api/v1/projects/default/services/web/redeploy", "", 403},
		{"dok_readonly", "GET", "/api/v1/audit", "", 403},
		// The owner's shop token is a Developer on shop alone.
		{"dok_shop", "GET", "/api/v1/projects/default/services", "", 404},
		{"dok_shop", "POST", "/api/v1/projects/shop/eject", `{}`, 200},
		{"dok_shop", "POST", "/api/v1/projects/shop/eject", `{"with_secrets":true}`, 403},
		{"dok_shop", "GET", "/api/v1/members", "", 403},
		// The full token still can.
		{testToken, "GET", "/api/v1/members", "", 200},
	} {
		if got := call(c.token, c.method, c.path, c.body); got != c.want {
			t.Errorf("%s %s %s = %d, want %d", c.token, c.method, c.path, got, c.want)
		}
	}

	rec := serve(t, &fakeControlPlane{}, http.MethodPost, "/api/v1/tokens", `{"name":"claude","read_only":true,"projects":["shop"],"expires_in_days":30}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	h2 := newFakeAuth()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tokens", strings.NewReader(`{"name":"claude","read_only":true,"projects":["shop"],"expires_in_days":30}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec = httptest.NewRecorder()
	NewHandler(&fakeControlPlane{}, Options{Auth: h2, Log: slog.New(slog.DiscardHandler)}).ServeHTTP(rec, req)
	if s := h2.spec; !s.ReadOnly || len(s.Projects) != 1 || s.ExpiresIn != 30*24*time.Hour {
		t.Fatalf("spec %+v", s)
	}
	if rec := serve(t, &fakeControlPlane{}, http.MethodPost, "/api/v1/tokens", `{"name":"x","expires_in_days":9999}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("too long: %d", rec.Code)
	}

	// A scoped token makes tokens no wider than itself, and revokes only
	// itself.
	soon := time.Now().Add(48 * time.Hour)
	a.tokens["dok_soon"] = state.APIToken{ID: "tok_t", Name: "temp", ExpiresAt: &soon}
	for token, check := range map[string]func(auth.TokenSpec) bool{
		"dok_readonly": func(s auth.TokenSpec) bool { return s.ReadOnly },
		"dok_shop":     func(s auth.TokenSpec) bool { return !s.ReadOnly && len(s.Projects) == 1 && s.Projects[0] == "shop" },
		"dok_soon":     func(s auth.TokenSpec) bool { return s.ExpiresIn > 47*time.Hour && s.ExpiresIn <= 48*time.Hour },
		testToken:      func(s auth.TokenSpec) bool { return !s.ReadOnly && s.Projects == nil && s.ExpiresIn == 0 },
	} {
		a.spec = auth.TokenSpec{}
		if code := call(token, "POST", "/api/v1/tokens", `{"name":"wider"}`); code != http.StatusCreated || !check(a.spec) {
			t.Errorf("%s made %+v (%d)", token, a.spec, code)
		}
	}
	if code := call("dok_shop", "DELETE", "/api/v1/tokens/tok_1", ""); code != http.StatusForbidden {
		t.Errorf("scoped token revoked another: %d", code)
	}
	if code := call("dok_shop", "DELETE", "/api/v1/tokens/current", ""); code != http.StatusNoContent {
		t.Errorf("scoped token could not revoke itself: %d", code)
	}
}
