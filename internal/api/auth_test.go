package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/auth"
	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

const (
	testToken  = "slp_test"
	testCookie = "cookie-1"
	testPass   = "correct horse battery"
)

var owner = state.User{ID: "usr_1", Email: "me@example.com", Role: state.RoleOwner}

// fakeAuth knows one user, one token and one session.
type fakeAuth struct {
	mu      sync.Mutex
	setup   bool
	revoked []string
	created []string
	cookies map[string]bool
	// totp turns two-factor sign-in on; its code is always 123456.
	totp bool
	// users are the members other session cookies belong to; the rest
	// are the owner's.
	users       map[string]state.User
	requireTOTP bool
	// tokens are more API tokens, each the owner's, by secret.
	tokens  map[string]state.APIToken
	spec    auth.TokenSpec
	calls   []string
	updated state.MemberUpdate
	ssoFake
}

func newFakeAuth() *fakeAuth { return &fakeAuth{cookies: map[string]bool{testCookie: true}} }

func (f *fakeAuth) SetupNeeded() bool { return f.setup }

func (f *fakeAuth) Setup(_ context.Context, code, email, password string, _ auth.Client) (auth.NewSession, error) {
	if !f.setup {
		return auth.NewSession{}, auth.ErrSetupDone
	}
	if code != "ABCDE-FGHJK" {
		return auth.NewSession{}, auth.ErrBadSetupCode
	}
	f.setup = false
	return auth.NewSession{User: state.User{Email: email}, Cookie: "cookie-setup", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (f *fakeAuth) Login(_ context.Context, email, password, code string, _ auth.Client) (auth.NewSession, error) {
	if email != owner.Email || password != testPass {
		return auth.NewSession{}, auth.ErrInvalidCredentials
	}
	if err := f.secondFactor(code); err != nil {
		return auth.NewSession{}, err
	}
	if f.passkeyAt != "" {
		return auth.NewSession{}, &auth.SecondFactorError{Passkey: true}
	}
	f.mu.Lock()
	f.cookies["cookie-2"] = true
	f.mu.Unlock()
	return auth.NewSession{User: owner, Cookie: "cookie-2", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (f *fakeAuth) Logout(_ context.Context, cookie string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.cookies, cookie)
	return nil
}

func (f *fakeAuth) FromSession(_ context.Context, cookie string) (state.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.users[cookie]; ok {
		return u, nil
	}
	if !f.cookies[cookie] {
		return state.User{}, auth.ErrUnauthenticated
	}
	return owner, nil
}

func (f *fakeAuth) FromToken(_ context.Context, secret string) (state.User, state.APIToken, error) {
	if t, ok := f.tokens[secret]; ok {
		return owner, t, nil
	}
	if secret != testToken {
		return state.User{}, state.APIToken{}, auth.ErrUnauthenticated
	}
	return owner, state.APIToken{ID: "tok_1", Name: "cli"}, nil
}

func (f *fakeAuth) CreateToken(_ context.Context, u state.User, spec auth.TokenSpec) (auth.NewToken, error) {
	f.created = append(f.created, spec.Name)
	f.spec = spec
	return auth.NewToken{APIToken: state.APIToken{ID: "tok_2", Name: spec.Name, ReadOnly: spec.ReadOnly, Projects: spec.Projects}, Secret: "slp_new"}, nil
}

func (f *fakeAuth) TokenForPassword(ctx context.Context, email, password, code, name string, c auth.Client) (auth.NewToken, error) {
	if _, err := f.Login(ctx, email, password, code, c); err != nil {
		return auth.NewToken{}, err
	}
	return f.CreateToken(ctx, owner, auth.TokenSpec{Name: name})
}

func (f *fakeAuth) ListTokens(context.Context, state.User) ([]state.APIToken, error) {
	return []state.APIToken{{ID: "tok_1", Name: "cli"}, {ID: "tok_3", Name: "ci"}}, nil
}

func (f *fakeAuth) RevokeToken(_ context.Context, _ state.User, id string) error {
	if id == "tok_9" {
		return state.ErrNotFound
	}
	f.revoked = append(f.revoked, id)
	return nil
}

func (f *fakeAuth) Gate(u state.User) error {
	switch {
	case u.MustChangePassword:
		return auth.ErrMustChangePassword
	case !u.TOTP && f.requireTOTP:
		return auth.ErrTOTPSetupRequired
	}
	return nil
}

func (f *fakeAuth) RequireTOTP() bool { return f.requireTOTP }

func (f *fakeAuth) TeamSettings(context.Context) (state.TeamSettings, error) {
	return state.TeamSettings{RequireTOTP: f.requireTOTP, RequireSSO: f.requireSSO}, nil
}

func (f *fakeAuth) SetTeamSettings(_ context.Context, _ state.User, t state.TeamSettings) (state.TeamSettings, error) {
	f.requireTOTP, f.requireSSO = t.RequireTOTP, t.RequireSSO
	return t, nil
}

func (f *fakeAuth) call(c string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeAuth) ListMembers(context.Context) ([]state.User, error) {
	out := []state.User{owner}
	for _, u := range f.users {
		out = append(out, u)
	}
	return out, nil
}

func (f *fakeAuth) AddMember(_ context.Context, actor state.User, m auth.NewMember) (state.User, error) {
	f.call("add " + m.Email + " " + m.Role)
	return state.User{ID: "usr_new", Email: m.Email, Role: m.Role, MustChangePassword: true}, nil
}

func (f *fakeAuth) UpdateMember(_ context.Context, actor state.User, id string, m state.MemberUpdate) (state.User, error) {
	if id == "usr_owner" {
		return state.User{}, fmt.Errorf("%w: the owner cannot be changed", state.ErrInvalid)
	}
	f.call(fmt.Sprintf("update %s %s", id, m.Role))
	f.updated = m
	return state.User{ID: id, Role: m.Role}, nil
}

func (f *fakeAuth) ResetMemberPassword(_ context.Context, actor state.User, id, password string) (state.User, error) {
	f.call("password " + id)
	return state.User{ID: id, MustChangePassword: true}, nil
}

func (f *fakeAuth) ResetMemberTOTP(_ context.Context, actor state.User, id string) error {
	f.call("totp " + id)
	return nil
}

func (f *fakeAuth) RemoveMember(_ context.Context, actor state.User, id string) error {
	if id == "usr_gone" {
		return state.ErrNotFound
	}
	f.call("remove " + id)
	return nil
}

func (f *fakeAuth) ChangePassword(_ context.Context, u state.User, current, password, cookie string, _ auth.Client) (state.User, error) {
	if current != testPass {
		return state.User{}, fmt.Errorf("%w: the current password is wrong", state.ErrInvalid)
	}
	f.call("change " + u.Email + " keep " + cookie)
	u.MustChangePassword = false
	return u, nil
}

// browser sends requests as the dashboard does, with or without a session.
func browser(t *testing.T, h http.Handler, method, path, body, cookie string, csrf bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "slip.example.com"
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	}
	if csrf {
		req.Header.Set(RequestHeader, "1")
		req.Header.Set("Origin", "https://slip.example.com")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEveryRouteNeedsSignIn(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: newFakeAuth()})
	for _, route := range []string{
		"GET /api/v1/nodes", "POST /api/v1/join-tokens", "GET /api/v1/services", "GET /api/v1/projects",
		"PUT /api/v1/projects/default/services/web", "PUT /api/v1/projects/default/services/web/env",
		"POST /api/v1/projects/default/services/web/redeploy", "GET /api/v1/events", "GET /api/v1/tokens",
		"DELETE /api/v1/nodes/node-1", "GET /api/v1/projects/default/services/web/webhook",
		"PUT /api/v1/projects/shop/previews", "DELETE /api/v1/projects/shop/previews", "GET /api/v1/previews",
		"DELETE /api/v1/projects/shop/previews/pr-12", "POST /api/v1/projects/shop/previews",
		"GET /api/v1/projects/shop/services/web/branches",
		"GET /api/v1/auth/totp", "POST /api/v1/auth/totp/setup", "POST /api/v1/auth/totp/enable",
		"POST /api/v1/auth/totp/disable", "POST /api/v1/auth/totp/recovery-codes",
		"POST /api/v1/projects/shop/environments", "DELETE /api/v1/projects/shop/environments/staging",
	} {
		method, path, _ := strings.Cut(route, " ")
		for _, authz := range []string{"", "Bearer slp_wrong", "Basic abc"} {
			req := httptest.NewRequest(method, path, strings.NewReader("{}"))
			if authz != "" {
				req.Header.Set("Authorization", authz)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s with %q: %d", route, authz, rec.Code)
			}
		}
	}
	// These stay open.
	for _, path := range []string{"/healthz", "/api/v1/version", "/api/v1/openapi.json"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/nope", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no such API route") {
		t.Errorf("unknown route: %d %s", rec.Code, rec.Body)
	}
}

func TestSessionsAndForgery(t *testing.T) {
	f := newFakeAuth()
	h := NewHandler(&fakeControlPlane{}, Options{Auth: f})

	// Signing in needs the custom header, so another site cannot sign a
	// browser in to an account of its choosing.
	if rec := browser(t, h, http.MethodPost, "/api/v1/auth/login", `{"email":"me@example.com","password":"`+testPass+`"}`, "", false); rec.Code != http.StatusForbidden {
		t.Fatalf("login without header: %d", rec.Code)
	}
	if rec := browser(t, h, http.MethodPost, "/api/v1/auth/login", `{"email":"me@example.com","password":"nope"}`, "", true); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", rec.Code)
	}
	rec := browser(t, h, http.MethodPost, "/api/v1/auth/login", `{"email":"me@example.com","password":"`+testPass+`"}`, "", true)
	cookie := rec.Result().Cookies()
	if rec.Code != http.StatusOK || len(cookie) != 1 || cookie[0].Value != "cookie-2" || !cookie[0].HttpOnly ||
		cookie[0].SameSite != http.SameSiteStrictMode || cookie[0].Secure {
		t.Fatalf("login: %d %+v", rec.Code, cookie)
	}

	if rec := browser(t, h, http.MethodGet, "/api/v1/auth/session", "", "cookie-2", false); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), owner.Email) {
		t.Fatalf("session: %d %s", rec.Code, rec.Body)
	}
	if rec := browser(t, h, http.MethodGet, "/api/v1/nodes", "", "cookie-2", false); rec.Code != http.StatusOK {
		t.Fatalf("read with a session: %d", rec.Code)
	}
	// A change with a session cookie needs the header, and a matching Origin.
	body := `{"env":{"A":"1"}}`
	if rec := browser(t, h, http.MethodPut, "/api/v1/projects/default/services/web/env", body, "cookie-2", false); rec.Code != http.StatusForbidden {
		t.Fatalf("change without header: %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/default/services/web/env", strings.NewReader(body))
	req.Host = "slip.example.com"
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: "cookie-2"})
	req.Header.Set(RequestHeader, "1")
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("change from another origin: %d", rec.Code)
	}
	if rec := browser(t, h, http.MethodPut, "/api/v1/projects/default/services/web/env", body, "cookie-2", true); rec.Code != http.StatusOK {
		t.Fatalf("change from the dashboard: %d %s", rec.Code, rec.Body)
	}

	rec = browser(t, h, http.MethodPost, "/api/v1/auth/logout", "", "cookie-2", true)
	if rec.Code != http.StatusNoContent || rec.Result().Cookies()[0].MaxAge != -1 {
		t.Fatalf("logout: %d %+v", rec.Code, rec.Result().Cookies())
	}
	if rec := browser(t, h, http.MethodGet, "/api/v1/nodes", "", "cookie-2", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", rec.Code)
	}

	// Over HTTPS, through a proxy, the cookie is Secure.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"me@example.com","password":"`+testPass+`"}`))
	req.Header.Set(RequestHeader, "1")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if c := rec.Result().Cookies(); len(c) != 1 || !c[0].Secure {
		t.Fatalf("secure cookie: %+v", c)
	}
}

func TestSetupAndTokens(t *testing.T) {
	f := newFakeAuth()
	f.setup = true
	h := NewHandler(&fakeControlPlane{}, Options{Auth: f})
	rec := browser(t, h, http.MethodGet, "/api/v1/auth/session", "", "", false)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"setup_needed":true`) {
		t.Fatalf("session before setup: %d %s", rec.Code, rec.Body)
	}
	if rec := browser(t, h, http.MethodPost, "/api/v1/auth/setup", `{"code":"WRONG","email":"a@b.co","password":"x"}`, "", true); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong code: %d", rec.Code)
	}
	if rec := browser(t, h, http.MethodPost, "/api/v1/auth/setup", `{"code":"ABCDE-FGHJK","email":"a@b.co","password":"x"}`, "", true); rec.Code != http.StatusCreated || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body)
	}
	if rec := browser(t, h, http.MethodPost, "/api/v1/auth/setup", `{"code":"ABCDE-FGHJK","email":"a@b.co","password":"x"}`, "", true); rec.Code != http.StatusConflict {
		t.Fatalf("second setup: %d", rec.Code)
	}

	// slip login swaps a password for a token; no session or header needed.
	rec = browser(t, h, http.MethodPost, "/api/v1/auth/tokens", `{"email":"me@example.com","password":"`+testPass+`","name":"slip on laptop"}`, "", false)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"token":"slp_new"`) {
		t.Fatalf("token for password: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, &fakeControlPlane{}, http.MethodGet, "/api/v1/tokens", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"tok_1","user_id":"","name":"cli","prefix":"","created_at":"0001-01-01T00:00:00Z","last_used_at":null,"current":true`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	for path, want := range map[string]int{"/api/v1/tokens/current": http.StatusNoContent, "/api/v1/tokens/tok_3": http.StatusNoContent, "/api/v1/tokens/tok_9": http.StatusNotFound} {
		if rec := serve(t, &fakeControlPlane{}, http.MethodDelete, path, ""); rec.Code != want {
			t.Errorf("DELETE %s: %d, want %d", path, rec.Code, want)
		}
	}
}

func (f *fakeControlPlane) GetService(_ context.Context, project, env, name string) (controlplane.ServiceView, error) {
	if name != "web" {
		return controlplane.ServiceView{}, controlplane.ErrNotFound
	}
	return controlplane.ServiceView{Service: state.Service{Project: project, Name: name, Spec: workload.Spec{Name: name, Image: "nginx"}}}, nil
}

func (f *fakeControlPlane) Redeploy(_ context.Context, project, env, name string) (controlplane.ServiceView, error) {
	f.redeployed = project + "/" + name
	return controlplane.ServiceView{Service: state.Service{Project: project, Name: name, Deploy: state.DeploySummary{Number: 5, Status: state.DeployPending}}}, nil
}

func (f *fakeControlPlane) SetEnv(_ context.Context, project, env, name string, change state.EnvChange) (controlplane.ServiceView, error) {
	if change.Env["BAD KEY"] != "" {
		return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
	}
	f.setEnv, f.changeEnv, f.setSecrets, f.gotEnv = change.Env, change.ChangeEnv, change.Secrets, env
	return controlplane.ServiceView{Service: state.Service{Project: project, Environment: env, Name: name}}, nil
}

func (f *fakeControlPlane) Shared(context.Context, string, string) (controlplane.SharedView, error) {
	return controlplane.SharedView{SharedVariables: state.SharedVariables{Env: map[string]string{"REGION": "eu"}, SecretKeys: []string{"KEY"}}}, nil
}

func (f *fakeControlPlane) SetShared(_ context.Context, project, env string, change state.EnvChange) (controlplane.SharedView, error) {
	f.setEnv, f.changeEnv, f.setSecrets, f.gotEnv = change.Env, change.ChangeEnv, change.Secrets, env
	return controlplane.SharedView{}, nil
}

func (f *fakeControlPlane) SetSecretStore(_ context.Context, _, env string, req controlplane.SetSecretStore) (controlplane.SharedView, error) {
	f.gotEnv, f.gotStore = env, req
	return controlplane.SharedView{}, nil
}

func (f *fakeControlPlane) SyncSecretStore(context.Context, string, string) (controlplane.SharedView, error) {
	return controlplane.SharedView{}, controlplane.ErrNotFound
}

func (f *fakeControlPlane) RemoveSecretStore(context.Context, string, string) (controlplane.SharedView, error) {
	return controlplane.SharedView{}, nil
}

func (f *fakeControlPlane) DuplicateService(_ context.Context, project, env, from, name string) (controlplane.ServiceView, error) {
	if name == "" {
		return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
	}
	return controlplane.ServiceView{Service: state.Service{Project: project, Environment: env, Name: name}}, nil
}

func TestSharedAndDuplicate(t *testing.T) {
	f := &fakeControlPlane{}
	const shared = "/api/v1/projects/shop/shared?environment=staging"
	if rec := serve(t, f, http.MethodGet, shared, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"secret_keys":["KEY"]`) {
		t.Errorf("get: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, shared, `{"env":{"A":"1"},"secrets":{"B":null}}`); rec.Code != http.StatusOK || f.gotEnv != "staging" || f.setEnv["A"] != "1" || len(f.setSecrets) != 1 {
		t.Errorf("set: %d %v %v", rec.Code, f.setEnv, f.setSecrets)
	}
	if rec := serve(t, f, http.MethodPut, shared, `{}`); rec.Code != http.StatusBadRequest {
		t.Errorf("nothing to set: %d", rec.Code)
	}
	const dup = "/api/v1/projects/shop/services/web/duplicate"
	if rec := serve(t, f, http.MethodPost, dup, `{"name":"web2"}`); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"name":"web2"`) {
		t.Errorf("duplicate: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, dup, `{}`); rec.Code != http.StatusBadRequest {
		t.Errorf("without a name: %d", rec.Code)
	}
}

func (f *fakeControlPlane) Subscribe() *controlplane.Subscription {
	if f.events == nil {
		f.events = controlplane.NewBroker()
	}
	return f.events.Subscribe()
}

func TestServiceActions(t *testing.T) {
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/default/services/web", ""); rec.Code != http.StatusOK {
		t.Fatalf("get: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/default/services/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("get missing: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/default/services/web/redeploy", ""); rec.Code != http.StatusOK || f.redeployed != "default/web" {
		t.Fatalf("redeploy: %d %q", rec.Code, f.redeployed)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/projects/default/services/web/env", `{"env":{"A":"1","B":""}}`); rec.Code != http.StatusOK || f.setEnv["A"] != "1" || len(f.setEnv) != 2 {
		t.Fatalf("env: %d %v", rec.Code, f.setEnv)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/projects/default/services/web/env", `{"env":{"BAD KEY":"1"}}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad env: %d", rec.Code)
	}
}

func TestEventStream(t *testing.T) {
	eventCoalesce = 20 * time.Millisecond
	f := &fakeControlPlane{events: controlplane.NewBroker()}
	srv := httptest.NewServer(NewHandler(f, Options{Auth: newFakeAuth(), Log: slog.New(slog.DiscardHandler)}))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	r := bufio.NewReader(resp.Body)
	next := func() (string, controlplane.Event) {
		t.Helper()
		var name string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			line = strings.TrimSpace(line)
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				var e controlplane.Event
				_ = json.Unmarshal([]byte(v), &e)
				return name, e
			}
		}
	}
	if name, _ := next(); name != "hello" {
		t.Fatalf("first event %q", name)
	}
	// A burst with repeats arrives as distinct events.
	e1 := controlplane.Event{Kind: controlplane.EventService, Project: "default", Service: "web"}
	e2 := controlplane.Event{Kind: controlplane.EventBuild, Project: "default", Service: "web"}
	f.events.Publish(e1)
	f.events.Publish(e1)
	f.events.Publish(e2)
	if name, e := next(); name != "change" || e != e1 {
		t.Fatalf("first change %q %+v", name, e)
	}
	if _, e := next(); e != e2 {
		t.Fatalf("second change %+v", e)
	}
}
