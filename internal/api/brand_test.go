package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) Brand(context.Context) (state.Brand, error) { return f.brand, nil }

func (f *fakeControlPlane) SetBrand(_ context.Context, b state.Brand) (state.Brand, error) {
	f.brand = b
	return b, nil
}

func (f *fakeControlPlane) BrandLogo(context.Context) (state.BrandLogo, error) {
	return state.BrandLogo{Type: "image/svg+xml", Data: []byte(f.logo)}, nil
}

func (f *fakeControlPlane) SetBrandLogo(_ context.Context, data []byte) (state.Brand, error) {
	f.logo = string(data)
	return f.brand, nil
}

func TestBrand(t *testing.T) {
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: teamAuth()})
	for _, c := range []struct {
		method, path, body, cookie string
		code                       int
		want                       string
	}{
		{"PUT", "/api/v1/brand", `{"name":"Acme"}`, "c-dev", http.StatusForbidden, ""},
		{"PUT", "/api/v1/brand/logo", `<svg/>`, "c-dev", http.StatusForbidden, ""},
		{"PUT", "/api/v1/brand", `{"name":"Acme","accent":"#f97316"}`, "c-admin", http.StatusOK, `"Acme"`},
		{"PUT", "/api/v1/brand/logo", "", "c-admin", http.StatusBadRequest, ""},
		{"PUT", "/api/v1/brand/logo", strings.Repeat("x", 600<<10), "c-admin", http.StatusRequestEntityTooLarge, ""},
		{"PUT", "/api/v1/brand/logo", `<svg/>`, "c-admin", http.StatusOK, ""},
		// The sign-in page shows them to anyone.
		{"GET", "/api/v1/brand", "", "", http.StatusOK, `"accent":"#f97316"`},
		{"GET", "/api/v1/auth/session", "", "", http.StatusUnauthorized, `"brand":{"name":"Acme"`},
		{"GET", "/api/v1/brand/logo", "", "", http.StatusOK, `<svg/>`},
	} {
		rec := browser(t, h, c.method, c.path, c.body, c.cookie, true)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s %s as %q: %d %.200s", c.method, c.path, c.cookie, rec.Code, rec.Body)
		}
		if strings.HasSuffix(c.path, "logo") && c.method == "GET" && !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Error("a logo may run scripts")
		}
	}
}
