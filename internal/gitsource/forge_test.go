package gitsource

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeForge records each call and answers from routes, keyed by
// "METHOD path?query".
type fakeForge struct {
	mu     sync.Mutex
	calls  []string
	bodies map[string]map[string]any
	auth   map[string]string
	routes map[string]string
}

func (f *fakeForge) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			key += "?" + r.URL.RawQuery
		}
		f.mu.Lock()
		f.calls = append(f.calls, key)
		if f.bodies == nil {
			f.bodies, f.auth = map[string]map[string]any{}, map[string]string{}
		}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			f.bodies[key] = m
		}
		f.auth[key] = r.Header.Get("Authorization") + r.Header.Get("PRIVATE-TOKEN")
		answer, ok := f.routes[key]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestForgeGitLab(t *testing.T) {
	ff := &fakeForge{routes: map[string]string{
		"GET /user": `{"username":"bot"}`,
		"GET /projects?membership=true&simple=true&archived=false&order_by=last_activity_at&per_page=100&page=1": `[
			{"path_with_namespace":"acme/web","http_url_to_repo":"https://gitlab.com/acme/web.git","default_branch":"main","visibility":"private"}]`,
		"GET /projects/acme%2Fweb/hooks?per_page=100":         `[{"id":5,"url":"https://other"}]`,
		"POST /projects/acme%2Fweb/hooks":                     `{"id":6}`,
		"POST /projects/acme%2Fweb/statuses/abc":              `{}`,
		"POST /projects/acme%2Fweb/merge_requests/7/notes":    `{"id":99}`,
		"PUT /projects/acme%2Fweb/merge_requests/7/notes/99":  `{"id":99}`,
		"GET /projects/acme%2Fweb/members/all/42":             `{"access_level":30}`,
		"GET /projects/acme%2Fweb/members/all/43":             `{"access_level":20}`,
		"DELETE /projects/acme%2Fweb/hooks/6":                 `{}`,
		"GET /projects/acme%2Fweb/repository/commits/abc1234": `{"id":"0123456789012345678901234567890123456789"}`,
	}}
	srv := ff.serve(t)
	f := &Forge{Provider: GitLab, Base: "https://gitlab.com", Token: "tok", HTTP: srv.Client(), API: srv.URL}
	ctx := context.Background()
	if who, err := f.Account(ctx, ""); err != nil || who != "bot" {
		t.Fatalf("account %q %v", who, err)
	}
	repos, err := f.Repos(ctx, "")
	if err != nil || len(repos) != 1 || repos[0].FullName != "acme/web" || !repos[0].Private || repos[0].DefaultBranch != "main" {
		t.Fatalf("repos %+v %v", repos, err)
	}
	if id, err := f.EnsureHook(ctx, "acme/web", "https://dok/hooks/git/connections/c1", "sec"); err != nil || id != "6" {
		t.Fatalf("hook %q %v", id, err)
	}
	if b := ff.bodies["POST /projects/acme%2Fweb/hooks"]; b["token"] != "sec" || b["merge_requests_events"] != true {
		t.Fatalf("hook body %v", b)
	}
	if err := f.SetStatus(ctx, "acme/web", "abc", "main", "https://dok", Status{State: StatusPending, Context: "dokforge/web", Description: "Building"}); err != nil {
		t.Fatal(err)
	}
	if b := ff.bodies["POST /projects/acme%2Fweb/statuses/abc"]; b["state"] != "running" || b["name"] != "dokforge/web" || b["ref"] != "main" {
		t.Fatalf("status %v", b)
	}
	if id, err := f.Comment(ctx, "acme/web", 7, 0, "hi"); err != nil || id != 99 {
		t.Fatalf("comment %d %v", id, err)
	}
	if id, err := f.Comment(ctx, "acme/web", 7, 99, "edited"); err != nil || id != 99 {
		t.Fatalf("edit %d %v", id, err)
	}
	// A deleted comment gets a new one.
	if id, err := f.Comment(ctx, "acme/web", 7, 98, "again"); err != nil || id != 99 {
		t.Fatalf("recreate %d %v", id, err)
	}
	for user, want := range map[string]bool{"42": true, "43": false, "44": false} {
		if ok, err := f.CanWrite(ctx, "acme/web", user); err != nil || ok != want {
			t.Errorf("can write %s: %v %v", user, ok, err)
		}
	}
	if err := f.DeleteHook(ctx, "acme/web", "6"); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteHook(ctx, "acme/web", "7"); err != nil {
		t.Fatalf("a hook already gone: %v", err)
	}
	if sha, err := f.Commit(ctx, "acme/web", "abc1234"); err != nil || len(sha) != 40 {
		t.Fatalf("commit %q %v", sha, err)
	}
	if ff.auth["GET /user"] != "tok" {
		t.Fatalf("auth %q", ff.auth["GET /user"])
	}
}

func TestForgeGitea(t *testing.T) {
	ff := &fakeForge{routes: map[string]string{
		"GET /user":                                        `{"login":"bot"}`,
		"GET /user/repos?limit=50&page=1":                  `[{"full_name":"acme/web","clone_url":"https://git.example.com/acme/web.git","private":true},{"full_name":"acme/old","archived":true}]`,
		"GET /repos/acme/web/hooks?limit=50":               `[{"id":3,"config":{"url":"https://dok/hooks/git/connections/c1"}}]`,
		"PATCH /repos/acme/web/hooks/3":                    `{}`,
		"POST /repos/acme/web/statuses/abc":                `{}`,
		"POST /repos/acme/web/issues/3/comments":           `{"id":11}`,
		"PATCH /repos/acme/web/issues/comments/11":         `{"id":11}`,
		"GET /repos/acme/web/collaborators/bob/permission": `{"permission":"write"}`,
		"GET /repos/acme/web/collaborators/eve/permission": `{"permission":"read"}`,
	}}
	srv := ff.serve(t)
	f := &Forge{Provider: Gitea, Base: "https://git.example.com", Token: "tok", HTTP: srv.Client(), API: srv.URL}
	ctx := context.Background()
	repos, err := f.Repos(ctx, "")
	if err != nil || len(repos) != 1 || repos[0].CloneURL != "https://git.example.com/acme/web.git" {
		t.Fatalf("repos %+v %v", repos, err)
	}
	// The hook is there already: it is updated, not added again.
	if id, err := f.EnsureHook(ctx, "acme/web", "https://dok/hooks/git/connections/c1", "sec"); err != nil || id != "3" {
		t.Fatalf("hook %q %v", id, err)
	}
	if b := ff.bodies["PATCH /repos/acme/web/hooks/3"]; b["type"] != "gitea" || b["config"].(map[string]any)["secret"] != "sec" {
		t.Fatalf("hook body %v", b)
	}
	// So it is when the dashboard has another address: two would deploy every
	// push twice.
	if id, err := f.EnsureHook(ctx, "acme/web", "https://panel.example.com/hooks/git/connections/c1", "sec"); err != nil || id != "3" {
		t.Fatalf("hook at another address %q %v", id, err)
	}
	if b := ff.bodies["PATCH /repos/acme/web/hooks/3"]; b["config"].(map[string]any)["url"] != "https://panel.example.com/hooks/git/connections/c1" {
		t.Fatalf("hook body %v", b)
	}
	if err := f.SetStatus(ctx, "acme/web", "abc", "main", "", Status{State: StatusFailure, Context: "dokforge/web"}); err != nil {
		t.Fatal(err)
	}
	if b := ff.bodies["POST /repos/acme/web/statuses/abc"]; b["state"] != "failure" {
		t.Fatalf("status %v", b)
	}
	if id, err := f.Comment(ctx, "acme/web", 3, 0, "hi"); err != nil || id != 11 {
		t.Fatalf("comment %d %v", id, err)
	}
	if _, err := f.Comment(ctx, "acme/web", 3, 11, "edit"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := f.CanWrite(ctx, "acme/web", "bob"); !ok {
		t.Error("bob can write")
	}
	if ok, _ := f.CanWrite(ctx, "acme/web", "eve"); ok {
		t.Error("eve can only read")
	}
	if !strings.HasPrefix(ff.auth["GET /user/repos?limit=50&page=1"], "token ") {
		t.Fatalf("auth %q", ff.auth["GET /user/repos?limit=50&page=1"])
	}
}

func TestForgeBitbucket(t *testing.T) {
	ff := &fakeForge{routes: map[string]string{}}
	srv := ff.serve(t)
	ff.routes["GET /repositories/acme?pagelen=1"] = `{"values":[]}`
	ff.routes["GET /repositories/acme?pagelen=100&sort=-updated_on"] = `{"values":[{"full_name":"acme/web","is_private":true,
		"mainbranch":{"name":"main"},"links":{"html":{"href":"https://bitbucket.org/acme/web"}}}],"next":"` + srv.URL + `/repositories/acme?page=2"}`
	ff.routes["GET /repositories/acme?page=2"] = `{"values":[{"full_name":"acme/api"}]}`
	ff.routes["GET /repositories/acme/web/hooks?pagelen=100"] = `{"values":[]}`
	ff.routes["POST /repositories/acme/web/hooks"] = `{"uuid":"{abc-1}"}`
	ff.routes["POST /repositories/acme/web/commit/abc/statuses/build"] = `{}`
	ff.routes["POST /repositories/acme/web/pullrequests/12/comments"] = `{"id":5}`
	ff.routes["GET /workspaces/acme/permissions/repositories/web?q=user.account_id%3D%22557058%3Aabc%22"] = `{"values":[{"permission":"write"}]}`
	ff.routes["GET /workspaces/acme/permissions/repositories/web?q=user.account_id%3D%22nobody%22"] = `{"values":[]}`
	f := &Forge{Provider: Bitbucket, Base: "https://bitbucket.org", Token: "tok", HTTP: srv.Client(), API: srv.URL}
	ctx := context.Background()
	if who, err := f.Account(ctx, "acme"); err != nil || who != "acme" {
		t.Fatalf("account %q %v", who, err)
	}
	repos, err := f.Repos(ctx, "acme")
	if err != nil || len(repos) != 2 || repos[0].CloneURL != "https://bitbucket.org/acme/web.git" || repos[0].DefaultBranch != "main" {
		t.Fatalf("repos %+v %v", repos, err)
	}
	if id, err := f.EnsureHook(ctx, "acme/web", "https://dok/hooks/git/connections/c1", "sec"); err != nil || id != "{abc-1}" {
		t.Fatalf("hook %q %v", id, err)
	}
	if err := f.SetStatus(ctx, "acme/web", "abc", "feat", "", Status{State: StatusSuccess, Context: "dokforge/web", Description: "Deployed"}); err != nil {
		t.Fatal(err)
	}
	b := ff.bodies["POST /repositories/acme/web/commit/abc/statuses/build"]
	if b["state"] != "SUCCESSFUL" || b["key"] != "dokforge/web" || b["refname"] != "feat" || b["url"] != "https://bitbucket.org/acme/web/commits/abc" {
		t.Fatalf("status %v", b)
	}
	if id, err := f.Comment(ctx, "acme/web", 12, 0, "hi"); err != nil || id != 5 {
		t.Fatalf("comment %d %v", id, err)
	}
	if b := ff.bodies["POST /repositories/acme/web/pullrequests/12/comments"]; b["content"].(map[string]any)["raw"] != "hi" {
		t.Fatalf("comment body %v", b)
	}
	if ok, err := f.CanWrite(ctx, "acme/web", "557058:abc"); err != nil || !ok {
		t.Errorf("can write: %v %v", ok, err)
	}
	if ok, err := f.CanWrite(ctx, "acme/web", "nobody"); err != nil || ok {
		t.Errorf("nobody: %v %v", ok, err)
	}
	if ff.auth["POST /repositories/acme/web/hooks"] != "Bearer tok" {
		t.Fatalf("auth %q", ff.auth["POST /repositories/acme/web/hooks"])
	}
}

func TestSameHook(t *testing.T) {
	const ours = "https://panel.example.com/hooks/git/connections/c1"
	for found, want := range map[string]bool{
		ours: true,
		"https://203-0-113-1.sslip.io/hooks/git/connections/c1": true,
		"https://panel.example.com/hooks/git/connections/c2":    false,
		"https://panel.example.com/":                            false,
		"https://ci.example.com":                                false,
		"%zz":                                                   false,
	} {
		if got := sameHook(found, ours); got != want {
			t.Errorf("%s: %v", found, got)
		}
	}
	if sameHook("https://a.example.com/", "https://b.example.com/") {
		t.Error("a path that says nothing")
	}
}
