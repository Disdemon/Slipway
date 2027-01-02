package gitsource

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

const (
	mainSHA = "1111111111111111111111111111111111111111"
	devSHA  = "2222222222222222222222222222222222222222"
	tagSHA  = "3333333333333333333333333333333333333333"
)

func advertisement() string {
	return pkt("# service=git-upload-pack\n") + "0000" +
		pkt(mainSHA+" HEAD\x00multi_ack side-band-64k symref=HEAD:refs/heads/main\n") +
		pkt(mainSHA+" refs/heads/main\n") +
		pkt(devSHA+" refs/heads/feature/x\n") +
		pkt(tagSHA+" refs/tags/v1\n") +
		pkt(mainSHA+" refs/tags/v1^{}\n") +
		"0000"
}

func gitServer(t *testing.T, token string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/acme/web.git/info/refs" || r.URL.Query().Get("service") != "git-upload-pack" {
			http.NotFound(w, r)
			return
		}
		if token != "" {
			if _, pw, ok := r.BasicAuth(); !ok || pw != token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		fmt.Fprint(w, advertisement())
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestResolveBranch(t *testing.T) {
	srv := gitServer(t, "")
	ctx := context.Background()
	for branch, want := range map[string]string{"main": mainSHA, "feature/x": devSHA} {
		got, err := ResolveBranch(ctx, srv.Client(), srv.URL+"/acme/web.git", branch, "")
		if err != nil || got != want {
			t.Errorf("%s: %q, %v", branch, got, err)
		}
	}
	if _, err := ResolveBranch(ctx, srv.Client(), srv.URL+"/acme/web.git", "v1", ""); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("a tag resolved as a branch: %v", err)
	}
	if _, err := ResolveBranch(ctx, srv.Client(), srv.URL+"/acme/missing.git", "main", ""); !errors.Is(err, ErrAccess) {
		t.Errorf("missing repo: %v", err)
	}
}

func TestBranches(t *testing.T) {
	srv := gitServer(t, "")
	names, head, err := Branches(context.Background(), srv.Client(), srv.URL+"/acme/web.git", "")
	if err != nil || head != "main" || strings.Join(names, " ") != "feature/x main" {
		t.Errorf("%v, starts on %q, %v", names, head, err)
	}
	if _, _, err := Branches(context.Background(), srv.Client(), srv.URL+"/acme/missing.git", ""); !errors.Is(err, ErrAccess) {
		t.Errorf("missing repo: %v", err)
	}
}

func TestResolveBranchWithToken(t *testing.T) {
	srv := gitServer(t, "ghp_x")
	ctx := context.Background()
	if _, err := ResolveBranch(ctx, srv.Client(), srv.URL+"/acme/web.git", "main", ""); !errors.Is(err, ErrAccess) {
		t.Errorf("no token: %v", err)
	}
	if got, err := ResolveBranch(ctx, srv.Client(), srv.URL+"/acme/web.git", "main", "ghp_x"); err != nil || got != mainSHA {
		t.Errorf("token: %q, %v", got, err)
	}
}

func TestDefaultBranch(t *testing.T) {
	srv := gitServer(t, "")
	ctx := context.Background()
	if got, err := DefaultBranch(ctx, srv.Client(), srv.URL+"/acme/web.git", ""); err != nil || got != "main" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := DefaultBranch(ctx, srv.Client(), srv.URL+"/acme/missing.git", ""); !errors.Is(err, ErrAccess) {
		t.Errorf("missing repo: %v", err)
	}
}

func TestResolveBranchRefusesNonGit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html>hi</html>")
	}))
	defer srv.Close()
	if _, err := ResolveBranch(context.Background(), srv.Client(), srv.URL+"/x.git", "main", ""); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Errorf("err = %v", err)
	}
}

func TestParseEmptyRepository(t *testing.T) {
	refs, _, err := parseAdvertisement(strings.NewReader(pkt("# service=git-upload-pack\n") + "0000" +
		pkt("0000000000000000000000000000000000000000 capabilities^{}\x00agent=git\n") + "0000"))
	if err != nil || len(refs) != 0 {
		t.Fatalf("refs %v, %v", refs, err)
	}
	if _, _, err := parseAdvertisement(strings.NewReader("zzzz")); err == nil {
		t.Fatal("garbage parsed")
	}
}

func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	body := `{"ref":"refs/heads/main"}`
	if !VerifySignature("s3cret", []byte(body), sign("s3cret", body)) {
		t.Fatal("good signature refused")
	}
	for _, header := range []string{sign("other", body), "", "sha1=abc", "sha256=zz", sign("s3cret", body+" ")} {
		if VerifySignature("s3cret", []byte(body), header) {
			t.Errorf("accepted %q", header)
		}
	}
	if VerifySignature("", []byte(body), sign("", body)) {
		t.Error("an empty secret verified")
	}
}

func TestPushEventTitle(t *testing.T) {
	var e PushEvent
	_ = json.Unmarshal([]byte(`{"ref":"refs/heads/main","after":"`+mainSHA+`","head_commit":{"message":"Fix it\n\nLonger"}}`), &e)
	if e.Title() != "Fix it" || e.After != mainSHA {
		t.Fatalf("%+v %q", e, e.Title())
	}
}

func TestSetStatus(t *testing.T) {
	var got Status
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got.State == "error" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"message":"bad"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	c := &StatusClient{API: srv.URL, HTTP: srv.Client()}
	err := c.Set(context.Background(), "ghp_x", "acme", "web", mainSHA,
		Status{State: StatusPending, Description: strings.Repeat("x", 200), Context: "dokforge/default/web"})
	if err != nil || auth != "Bearer ghp_x" || path != "/repos/acme/web/statuses/"+mainSHA ||
		got.Context != "dokforge/default/web" || len([]rune(got.Description)) != 140 {
		t.Fatalf("err %v auth %q path %q status %+v", err, auth, path, got)
	}
	if err := c.Set(context.Background(), "t", "a", "b", mainSHA, Status{State: "error"}); err == nil || !strings.Contains(err.Error(), "422") {
		t.Fatalf("err = %v", err)
	}
}

func TestComment(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		calls = append(calls, r.Method+" "+r.URL.Path+" "+in["body"])
		switch {
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/comments/7"):
			fmt.Fprint(w, `{"id":7}`)
		case r.Method == http.MethodPatch:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/shop/issues/12/comments":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":42}`)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	c := &StatusClient{API: srv.URL, HTTP: srv.Client()}
	ctx := context.Background()
	if id, err := c.Comment(ctx, "t", "acme", "shop", 12, 0, "new"); err != nil || id != 42 {
		t.Fatalf("new comment: %d, %v", id, err)
	}
	if id, err := c.Comment(ctx, "t", "acme", "shop", 12, 7, "edit"); err != nil || id != 7 {
		t.Fatalf("edit: %d, %v", id, err)
	}
	// A deleted comment is posted again.
	if id, err := c.Comment(ctx, "t", "acme", "shop", 12, 8, "again"); err != nil || id != 42 {
		t.Fatalf("deleted comment: %d, %v", id, err)
	}
	want := []string{
		"POST /repos/acme/shop/issues/12/comments new",
		"PATCH /repos/acme/shop/issues/comments/7 edit",
		"PATCH /repos/acme/shop/issues/comments/8 again",
		"POST /repos/acme/shop/issues/12/comments again",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
	if _, err := c.Comment(ctx, "t", "acme", "other", 1, 0, "x"); err == nil || !strings.Contains(err.Error(), "418") {
		t.Fatalf("an error: %v", err)
	}
}

func TestPullRequestFromFork(t *testing.T) {
	parse := func(body string) PullRequestEvent {
		var e PullRequestEvent
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	same := parse(`{"action":"opened","number":12,"pull_request":{"head":{"ref":"cart","sha":"abc","repo":{"full_name":"Acme/Shop"}},"base":{"ref":"main","repo":{"full_name":"acme/shop"}}}}`)
	if same.FromFork() || same.Number != 12 || same.PullRequest.Head.Ref != "cart" {
		t.Fatalf("same repository: %+v", same)
	}
	if !parse(`{"pull_request":{"head":{"repo":{"full_name":"eve/shop"}},"base":{"repo":{"full_name":"acme/shop"}}}}`).FromFork() {
		t.Error("a fork is not a fork")
	}
	if !parse(`{"pull_request":{"head":{"repo":null},"base":{"repo":{"full_name":"acme/shop"}}}}`).FromFork() {
		t.Error("a deleted head repository is not a fork")
	}
}
