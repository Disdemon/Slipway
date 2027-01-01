package api

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

// What a stranger writes does not end up in the audit log, nor fill it.
func TestStrangersAndTheAuditLog(t *testing.T) {
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: teamAuth(), Log: slog.New(slog.DiscardHandler)})
	login := func(from, body string) int {
		req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(body))
		req.Header.Set(RequestHeader, "1")
		req.RemoteAddr = from + ":1"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	var b strings.Builder
	for i := range 500 {
		fmt.Fprintf(&b, `"f%d":"junk",`, i)
	}
	login("10.0.0.1", `{`+b.String()+`"email":"`+strings.Repeat("e", 5000)+`"}`)
	if d := string(cp.audits[0].Details); strings.Contains(d, "junk") || len(d) > 400 || len(cp.audits[0].Actor) > 254 {
		t.Errorf("the log has %d bytes of details, %d of a name", len(d), len(cp.audits[0].Actor))
	}
	if code := login("10.0.0.1", `{"email":"`+strings.Repeat("e", strangerBody)+`"}`); code != http.StatusBadRequest {
		t.Errorf("a large body: %d", code)
	}
	for range refusedEach + 20 {
		login("10.0.0.1", `{"email":"a@example.com","password":"x"}`)
	}
	if n := len(cp.audits); n != refusedEach {
		t.Errorf("%d refusals of one address are kept", n)
	}
	login("10.0.0.2", `{"email":"a@example.com","password":"x"}`)
	if last := cp.audits[len(cp.audits)-1]; last.Address != "10.0.0.2" || !strings.Contains(string(last.Details), `"left_out":22`) {
		t.Errorf("another address: %+v %s", last, last.Details)
	}
	// Who gets in is always written down.
	if code := login("10.0.0.1", fmt.Sprintf(`{"email":%q,"password":%q}`, owner.Email, testPass)); code != http.StatusOK || cp.audits[len(cp.audits)-1].Status != http.StatusOK {
		t.Errorf("signed in: %d", code)
	}
}

// What is too long for the log is cut between characters, not within one.
func TestCutKeepsCharacters(t *testing.T) {
	cp := &fakeControlPlane{}
	req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"email":"`+strings.Repeat("é", 200)+`a"}`))
	req.Header.Set(RequestHeader, "1")
	req.Header.Set("User-Agent", "x"+strings.Repeat("é", 300))
	NewHandler(cp, Options{Auth: teamAuth()}).ServeHTTP(httptest.NewRecorder(), req)
	e := cp.audits[0]
	if e.UserAgent != "x"+strings.Repeat("é", 249) || e.Actor != strings.Repeat("é", 127) {
		t.Errorf("kept %q by %q", e.UserAgent, e.Actor)
	}
	for s, want := range map[string]string{"": "", "ab": "ab", "abc": "ab", "aé": "a", "€": ""} {
		if got := cut(s, 2); got != want {
			t.Errorf("cut(%q, 2) = %q, want %q", s, got, want)
		}
	}
}

func TestHTTPSStays(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth()})
	for proto, want := range map[string]string{"": "", "https": "max-age=15552000"} {
		req := httptest.NewRequest("GET", "/healthz", nil)
		req.Header.Set("X-Forwarded-Proto", proto)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Strict-Transport-Security"); got != want {
			t.Errorf("over %q: %q", proto, got)
		}
	}
}

// A Viewer sees what an app is made of, not the passwords in its file.
func TestViewersDoNotSeeAppFiles(t *testing.T) {
	h := NewHandler(&fakeControlPlane{stackContent: "POSTGRES_PASSWORD: hunter2"}, Options{Auth: teamAuth()})
	for cookie, want := range map[string]bool{"c-viewer": false, "c-dev": true} {
		for _, path := range []string{"/api/v1/projects/shop/stacks", "/api/v1/projects/shop/stacks/app"} {
			req := httptest.NewRequest("GET", path, nil)
			req.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || strings.Contains(body, "hunter2") != want || strings.Contains(body, "content_hidden") == want {
				t.Errorf("%s %s: %d %s", cookie, path, rec.Code, body)
			}
		}
	}
}

// slowBody is a delivery that is still arriving.
type slowBody struct{ until chan struct{} }

func (b slowBody) Read([]byte) (int, error) { <-b.until; return 0, io.EOF }

func TestOnlySoManyLargeDeliveries(t *testing.T) {
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: teamAuth(), Log: slog.New(slog.DiscardHandler)})
	until := make(chan struct{})
	done := make(chan struct{})
	for range hookSlots {
		go func() {
			req := httptest.NewRequest("POST", controlplane.GitHooksPath+"w1", slowBody{until})
			req.ContentLength = 20 << 20
			h.ServeHTTP(httptest.NewRecorder(), req)
			done <- struct{}{}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	ctx := t.Context()
	small := httptest.NewRequestWithContext(ctx, "POST", controlplane.GitHooksPath+"w1", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, small)
	if rec.Code == http.StatusServiceUnavailable {
		t.Error("a small delivery waited for the large ones")
	}
	close(until)
	for range hookSlots {
		<-done
	}
	// One for no webhook here is not read at all.
	cp.noHooks = true
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", controlplane.GitHooksPath+"nope", slowBody{make(chan struct{})}))
	if rec.Code != http.StatusNotFound {
		t.Errorf("an unknown webhook: %d", rec.Code)
	}
}

// Whoever is removed, or may do less, loses the terminal they have open.
func TestShellEndsWithItsMember(t *testing.T) {
	defer func(d time.Duration) { recheck = d }(recheck)
	recheck = 20 * time.Millisecond
	for name, change := range map[string]func(map[string]state.User){
		"removed": func(u map[string]state.User) { delete(u, "c-dev") },
		"a Viewer now": func(u map[string]state.User) {
			v := u["c-dev"]
			v.Role = state.RoleViewer
			u["c-dev"] = v
		},
		"limited to another project": func(u map[string]state.User) {
			v := u["c-dev"]
			v.AllProjects, v.Projects = false, []string{"blog"}
			u["c-dev"] = v
		},
	} {
		cp := &fakeControlPlane{}
		sh := newFakeShell()
		cp.shell = func(controlplane.ShellOptions) (controlplane.ShellSession, error) { return sh, nil }
		a := teamAuth()
		srv := httptest.NewServer(NewHandler(cp, Options{Auth: a, Log: slog.New(slog.DiscardHandler)}))
		ws, err := dialShell(t, srv, "/api/v1/projects/shop/services/web/shell", http.Header{"Cookie": {SessionCookie + "=c-dev"}})
		if err != nil {
			t.Fatal(err)
		}
		var m ShellMessage
		if err := websocket.JSON.Receive(ws, &m); err != nil || m.Session == "" {
			t.Fatalf("%s: %+v %v", name, m, err)
		}
		time.Sleep(100 * time.Millisecond) // still theirs
		a.mu.Lock()
		change(a.users)
		a.mu.Unlock()
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		for m = (ShellMessage{}); m.Exit == nil; {
			if err := websocket.JSON.Receive(ws, &m); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if !strings.Contains(m.Error, "signed out") {
			t.Errorf("%s: %+v", name, m)
		}
		ws.Close()
		srv.Close()
	}
}
