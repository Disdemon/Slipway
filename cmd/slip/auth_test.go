package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "slip-test")
	if err != nil {
		panic(err)
	}
	cfg := filepath.Join(dir, "slip.json")
	configPath = func() string { return cfg }
	os.Unsetenv("SLIP_TOKEN")
	os.Unsetenv("SLIP_SERVER")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// authSlipd checks tokens like slipd does and records what it was asked.
type authSlipd struct {
	mu        sync.Mutex
	setup     bool
	totp      bool // two-factor sign-in on; the code is 123456
	login     map[string]string
	auths     []string
	revoked   bool
	env       map[string]any
	redeploys int
}

func (f *authSlipd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	switch {
	case r.URL.Path == "/api/v1/auth/session" && r.Header.Get("Authorization") == "Bearer slp_dashboard":
		_, _ = io.WriteString(w, `{"user":{"email":"sso@example.com"}}`)
		return
	case r.URL.Path == "/api/v1/auth/session":
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"setup_needed":%v,"error":"sign in first"}`, f.setup)
		return
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/tokens":
		f.login = nil
		_ = json.NewDecoder(r.Body).Decode(&f.login)
		switch f.login["password"] {
		case "passkey person":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"confirm with your passkey","totp_required":false,"passkey_required":true}`)
			return
		case "sso person":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"this team signs in with single sign-on","sso_required":true}`)
			return
		}
		if f.login["password"] != "correct horse battery" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"wrong email or password"}`)
			return
		}
		if f.totp && f.login["code"] == "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"enter the code from your authenticator app","totp_required":true}`)
			return
		}
		if f.totp && f.login["code"] != "123456" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"wrong code; codes change every 30 seconds and work once"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"tok_1","token":"slp_secret"}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer slp_secret" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"sign in first"}`)
		return
	}
	switch {
	case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/tokens/current":
		f.revoked = true
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/default/services/web":
		_, _ = io.WriteString(w, `{"project":"default","name":"web","node_id":"node-1","spec":{"name":"web","image":"nginx","env":{"B":"2","A":"1"}},"deploy":{"number":4,"status":"succeeded"}}`)
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/default/services/web/env":
		var body struct {
			Env map[string]any `json:"env"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.env = body.Env
		_, _ = io.WriteString(w, `{"project":"default","name":"web","node_id":"node-1","deploy":{"number":5,"status":"pending"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/default/services/web/redeploy":
		f.redeploys++
		_, _ = io.WriteString(w, `{"project":"default","name":"web","node_id":"node-1","deploy":{"number":6,"status":"pending"}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/services":
		_, _ = io.WriteString(w, `{"services":[]}`)
	default:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"unexpected"}`)
	}
}

func TestLoginSavesATokenAndLogoutRevokesIt(t *testing.T) {
	f := &authSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	defer os.Remove(configPath())

	out, code := runCLI(t, srv, "ps")
	if code != 1 || !strings.Contains(out, "not signed in to "+srv.URL+"; run: slip login") {
		t.Fatalf("ps before login: %d %s", code, out)
	}
	stdin = strings.NewReader("me@example.com\nwrong password!!\n")
	if out, code := runCLI(t, srv, "login", "--password-stdin"); code != 1 || !strings.Contains(out, "wrong email or password") {
		t.Fatalf("wrong password: %d %s", code, out)
	}
	stdin = strings.NewReader("correct horse battery\n")
	out, code = runCLI(t, srv, "login", "--email", "me@example.com", "--password-stdin")
	if code != 0 || f.login["email"] != "me@example.com" || !strings.HasPrefix(f.login["name"], "slip on ") {
		t.Fatalf("login: %d %s %v", code, out, f.login)
	}
	cfg := loadConfig()
	if cfg.Server != srv.URL || cfg.Token != "slp_secret" {
		t.Fatalf("config %+v", cfg)
	}
	if st, err := os.Stat(configPath()); err != nil || (st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/') {
		t.Fatalf("config file mode: %v %v", st, err)
	}

	// The saved server and token are used without --server.
	var o, e strings.Builder
	if code := run([]string{"ps"}, &o, &e); code != 0 || !strings.Contains(o.String(), "No services yet") {
		t.Fatalf("ps after login: %d %s %s", code, o.String(), e.String())
	}
	if last := f.auths[len(f.auths)-1]; last != "Bearer slp_secret" {
		t.Fatalf("auth header %q", last)
	}

	if out, code := runCLI(t, srv, "logout"); code != 0 || !f.revoked || loadConfig().Token != "" {
		t.Fatalf("logout: %d %s", code, out)
	}
}

func TestLoginWithoutAPassword(t *testing.T) {
	f := &authSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	defer os.Remove(configPath())
	for _, pw := range []string{"passkey person", "sso person"} {
		stdin = strings.NewReader(pw + "\n")
		if out, code := runCLI(t, srv, "login", "--email", "me@example.com", "--password-stdin"); code != 1 ||
			!strings.Contains(out, "slip login --token-stdin") {
			t.Fatalf("%s: %d %s", pw, code, out)
		}
	}
	stdin = strings.NewReader("slp_nope\n")
	if out, code := runCLI(t, srv, "login", "--token-stdin"); code != 1 || !strings.Contains(out, "does not take that token") {
		t.Fatalf("a wrong token: %d %s", code, out)
	}
	stdin = strings.NewReader("  slp_dashboard\n")
	if out, code := runCLI(t, srv, "login", "--token-stdin"); code != 0 || !strings.Contains(out, "as sso@example.com") {
		t.Fatalf("token: %d %s", code, out)
	}
	if cfg := loadConfig(); cfg.Token != "slp_dashboard" || cfg.Email != "sso@example.com" || cfg.Server != srv.URL {
		t.Fatalf("config %+v", cfg)
	}
}

func TestLoginWhenSetupIsNeeded(t *testing.T) {
	srv := httptest.NewServer(&authSlipd{setup: true})
	defer srv.Close()
	out, code := runCLI(t, srv, "login", "--email", "me@example.com", "--password-stdin")
	if code != 1 || !strings.Contains(out, "setup code from slipd's log") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestEnvAndRedeploy(t *testing.T) {
	f := &authSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	t.Setenv("SLIP_TOKEN", "slp_secret")

	out, code := runCLI(t, srv, "env", "web")
	if code != 0 || out != "A=1\nB=2\n" {
		t.Fatalf("env: %d %q", code, out)
	}
	out, code = runCLI(t, srv, "env", "set", "--detach", "web", "C=x=y", "A=")
	if code != 0 || f.env["C"] != "x=y" || f.env["A"] != "" || f.env["B"] != "2" || !strings.Contains(out, "deploy #5 set on node-1") {
		t.Fatalf("set: %d %v %s", code, f.env, out)
	}
	if _, code = runCLI(t, srv, "env", "unset", "--detach", "web", "B"); code != 0 || len(f.env) != 1 || f.env["A"] != "1" {
		t.Fatalf("unset: %d %v", code, f.env)
	}
	if out, code = runCLI(t, srv, "env", "unset", "web", "NOPE"); code != 1 || !strings.Contains(out, "no variable NOPE") {
		t.Fatalf("unset missing: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "env", "set", "web", "nokey"); code != 1 {
		t.Fatalf("set without =: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "redeploy", "--detach", "web"); code != 0 || f.redeploys != 1 || !strings.Contains(out, "deploy #6") {
		t.Fatalf("redeploy: %d %s", code, out)
	}
}

func TestStreamCallsOncePerBurst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer slp_secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: hello\ndata: {}\n\n")
		for i := 0; i < 5; i++ {
			fmt.Fprint(w, "event: change\ndata: {\"kind\":\"service\"}\n\n")
		}
		w.(http.Flusher).Flush()
	}))
	defer srv.Close()
	c := &client{base: srv.URL, http: http.DefaultClient, token: "slp_secret"}
	calls := 0
	err := c.stream("/", func(string) error { calls++; return nil })
	if err != io.EOF || calls > 1 {
		t.Fatalf("%v, %d calls", err, calls)
	}
	c.token = "slp_wrong"
	if err := c.stream("/", func(string) error { return nil }); err == nil || !strings.Contains(err.Error(), "not valid any more") {
		t.Fatalf("bad token: %v", err)
	}
}

func TestLoginWithTwoFactor(t *testing.T) {
	f := &authSlipd{totp: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	defer os.Remove(configPath())

	// Asked for after the password, on the next line.
	stdin = strings.NewReader("correct horse battery\n123456\n")
	if out, code := runCLI(t, srv, "login", "--email", "me@example.com", "--password-stdin"); code != 0 ||
		!strings.Contains(out, "Code from your authenticator app") || f.login["code"] != "123456" {
		t.Fatalf("login with asked-for code: %d %s %v", code, out, f.login)
	}
	// Given up front.
	stdin = strings.NewReader("correct horse battery\n")
	if out, code := runCLI(t, srv, "login", "--email", "me@example.com", "--password-stdin", "--code", "123456"); code != 0 ||
		strings.Contains(out, "Code from") {
		t.Fatalf("login with --code: %d %s", code, out)
	}
	// None to give.
	stdin = strings.NewReader("correct horse battery\n")
	if out, code := runCLI(t, srv, "login", "--email", "me@example.com", "--password-stdin"); code != 1 || !strings.Contains(out, "with --code") {
		t.Fatalf("login without a code: %d %s", code, out)
	}
	// A wrong one.
	stdin = strings.NewReader("correct horse battery\n000000\n")
	if out, code := runCLI(t, srv, "login", "--email", "me@example.com", "--password-stdin"); code != 1 || !strings.Contains(out, "wrong code") {
		t.Fatalf("login with a wrong code: %d %s", code, out)
	}
}
