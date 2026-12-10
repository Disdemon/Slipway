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
	refs, err := parseAdvertisement(strings.NewReader(pkt("# service=git-upload-pack\n") + "0000" +
		pkt("0000000000000000000000000000000000000000 capabilities^{}\x00agent=git\n") + "0000"))
	if err != nil || len(refs) != 0 {
		t.Fatalf("refs %v, %v", refs, err)
	}
	if _, err := parseAdvertisement(strings.NewReader("zzzz")); err == nil {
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
		Status{State: StatusPending, Description: strings.Repeat("x", 200), Context: "slipway/default/web"})
	if err != nil || auth != "Bearer ghp_x" || path != "/repos/acme/web/statuses/"+mainSHA ||
		got.Context != "slipway/default/web" || len([]rune(got.Description)) != 140 {
		t.Fatalf("err %v auth %q path %q status %+v", err, auth, path, got)
	}
	if err := c.Set(context.Background(), "t", "a", "b", mainSHA, Status{State: "error"}); err == nil || !strings.Contains(err.Error(), "422") {
		t.Fatalf("err = %v", err)
	}
}
