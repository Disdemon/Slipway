package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/auth"
	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

// addressFake is the dashboard's addresses; the first of urls is the main one.
type addressFake struct {
	urls []string
	did  []string
	word string
}

func (f *fakeControlPlane) PublicURL() string {
	if len(f.address.urls) == 0 {
		return ""
	}
	return f.address.urls[0]
}

func (f *fakeControlPlane) OwnURL(host string) string {
	for _, u := range f.address.urls {
		if u == "https://"+host {
			return u
		}
	}
	return ""
}

func (f *fakeControlPlane) OwnURLs() []string { return f.address.urls }

func (f *fakeControlPlane) Addresses(context.Context) (controlplane.PanelAddresses, error) {
	out := controlplane.PanelAddresses{Addresses: []controlplane.PanelAddress{}}
	for i, u := range f.address.urls {
		out.Addresses = append(out.Addresses, controlplane.PanelAddress{URL: u, Domain: strings.TrimPrefix(u, "https://"), Main: i == 0})
	}
	return out, nil
}

func (f *fakeControlPlane) changeAddress(what, domain string) (controlplane.PanelAddresses, error) {
	if domain == "web.example.com" {
		return controlplane.PanelAddresses{}, state.ErrConflict
	}
	f.address.did = append(f.address.did, what+" "+domain)
	return f.Addresses(context.Background())
}

func (f *fakeControlPlane) AddAddress(_ context.Context, domain string) (controlplane.PanelAddresses, error) {
	return f.changeAddress("add", domain)
}

func (f *fakeControlPlane) RemoveAddress(_ context.Context, domain string) (controlplane.PanelAddresses, error) {
	return f.changeAddress("remove", domain)
}

func (f *fakeControlPlane) UseAddress(_ context.Context, domain string) (controlplane.PanelAddresses, error) {
	return f.changeAddress("use", domain)
}

func (f *fakeControlPlane) AddressCheckArrived(word string) bool { return word == f.address.word }

func TestAddresses(t *testing.T) {
	cp := &fakeControlPlane{address: addressFake{urls: []string{"https://slip.example.com"}, word: "w0rd"}}
	f := teamAuth()
	h := NewHandler(cp, Options{Auth: f})

	// An Admin sees them. Only the Owner changes them, for the main address is
	// where sign-in links lead.
	if rec := browser(t, h, "GET", "/api/v1/addresses", "", "c-viewer", true); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer: %d", rec.Code)
	}
	rec := browser(t, h, "GET", "/api/v1/addresses", "", "c-admin", true)
	var got controlplane.PanelAddresses
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || len(got.Addresses) != 1 || !got.Addresses[0].Main {
		t.Fatalf("an admin looks: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct{ method, path, did string }{
		{"PUT", "/api/v1/addresses/panel.example.com", "add panel.example.com"},
		{"POST", "/api/v1/addresses/panel.example.com/main", "use panel.example.com"},
		{"DELETE", "/api/v1/addresses/panel.example.com", "remove panel.example.com"},
	} {
		cp.address.did = nil
		if rec := browser(t, h, c.method, c.path, "", "c-admin", true); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "only the Owner") {
			t.Errorf("an admin: %s: %d %s", c.did, rec.Code, rec.Body)
		}
		if len(cp.address.did) > 0 {
			t.Errorf("an admin did %v", cp.address.did)
		}
		if rec := serve(t, cp, c.method, c.path, ""); rec.Code != http.StatusOK || len(cp.address.did) != 1 || cp.address.did[0] != c.did {
			t.Errorf("%s: %d %s, did %v", c.did, rec.Code, rec.Body, cp.address.did)
		}
		if e := cp.audits[len(cp.audits)-1]; !strings.HasPrefix(e.Action, "address.") || e.Target != "panel.example.com" {
			t.Errorf("audit %+v", e)
		}
	}
	if rec := serve(t, cp, "PUT", "/api/v1/addresses/web.example.com", ""); rec.Code != http.StatusConflict {
		t.Errorf("a service's domain: %d %s", rec.Code, rec.Body)
	}

	// The check needs no sign-in, and tells strangers nothing.
	for word, want := range map[string]int{"w0rd": http.StatusNoContent, "other": http.StatusNotFound} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", controlplane.AddressCheckPath+word, nil))
		if rec.Code != want {
			t.Errorf("check %s: %d", word, rec.Code)
		}
	}
}

// Each address works by itself: passkeys and providers belong to one.
func TestEachAddressWorks(t *testing.T) {
	f := newFakeAuth()
	f.buttons = []auth.SSOButton{{ID: "github", Name: "GitHub"}}
	h := NewHandler(&fakeControlPlane{address: addressFake{urls: []string{"https://panel.example.com", "https://slip.example.com"}}},
		Options{Auth: f, PublicURL: "https://slip.example.com"})
	serve := func(method, host, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host = host
		req.Header.Set(RequestHeader, "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, host := range []string{"panel.example.com", "slip.example.com"} {
		if rec := serve("GET", host, "/api/v1/auth/sso/github/start", ""); !strings.HasPrefix(rec.Header().Get("Location"), "https://github.example/") {
			t.Errorf("start at %s: %d %s", host, rec.Code, rec.Header().Get("Location"))
		}
		if got := f.bases[len(f.bases)-1]; got != "https://"+host {
			t.Errorf("a sign-in at %s comes back to %s", host, got)
		}
		if rec := serve("GET", host, "/api/v1/auth/session", ""); !strings.Contains(rec.Body.String(), `"passkeys":true`) {
			t.Errorf("session at %s: %s", host, rec.Body)
		}
	}
	// Anywhere else, they move to the main one.
	if rec := serve("GET", "203.0.113.5:7070", "/api/v1/auth/sso/github/start", ""); rec.Header().Get("Location") != "https://panel.example.com/api/v1/auth/sso/github/start" {
		t.Errorf("start elsewhere: %s", rec.Header().Get("Location"))
	}

	// Who made their passkey at one address learns so at another, after the
	// right password only.
	f.passkeyAt = "https://slip.example.com"
	login := func(password string) string {
		return serve("POST", "panel.example.com", "/api/v1/auth/login", `{"email":"me@example.com","password":"`+password+`"}`).Body.String()
	}
	if got := login(testPass); !strings.Contains(got, `"passkey_at":"https://slip.example.com"`) || !strings.Contains(got, `"passkey_required":true`) {
		t.Errorf("a passkey made elsewhere: %s", got)
	}
	if got := login("wrong password!"); strings.Contains(got, "slip.example.com") {
		t.Errorf("a wrong password: %s", got)
	}
}
