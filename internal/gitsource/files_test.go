package gitsource

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadFileFromGitHub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/shop/contents/deploy/my%20compose.yaml" && r.URL.Path != "/repos/acme/shop/contents/deploy/my compose.yaml" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("ref") != "abc" || r.Header.Get("Authorization") != "Bearer tok" ||
			r.Header.Get("Accept") != "application/vnd.github.raw+json" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Write([]byte("services: {}\n"))
	}))
	defer srv.Close()
	got, err := ReadFile(context.Background(), srv.Client(), srv.URL, "https://github.com/acme/shop.git", "abc", "deploy/my compose.yaml", "tok")
	if err != nil || string(got) != "services: {}\n" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := ReadFile(context.Background(), srv.Client(), srv.URL, "https://github.com/acme/shop.git", "abc", "missing.yaml", "tok"); !errors.Is(err, ErrNoFile) {
		t.Fatalf("missing: %v", err)
	}

	// Without a token, a public file comes from raw.githubusercontent.com.
	raw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/acme/shop/abc/compose.yaml" || r.Header.Get("Authorization") != "" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte("raw"))
	}))
	defer raw.Close()
	defer func(old string) { rawGitHub = old }(rawGitHub)
	rawGitHub = raw.URL
	if got, err := ReadFile(context.Background(), raw.Client(), srv.URL, "https://github.com/acme/shop", "abc", "compose.yaml", ""); err != nil || string(got) != "raw" {
		t.Fatalf("raw: %q %v", got, err)
	}
}

func TestReadFileFromOtherHosts(t *testing.T) {
	for _, c := range []struct{ host, path string }{
		{"gitlab", "/acme/shop/-/raw/abc/compose.yaml"},
		{"gitea", "/acme/shop/raw/commit/abc/compose.yaml"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != c.path {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write([]byte(c.host))
		}))
		got, err := ReadFile(context.Background(), srv.Client(), "", srv.URL+"/acme/shop.git", "abc", "compose.yaml", "")
		srv.Close()
		if err != nil || string(got) != c.host {
			t.Errorf("%s: %q %v", c.host, got, err)
		}
	}

	// A host that answers with a page, not the file, has no such file.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<html>sign in</html>"))
	}))
	defer srv.Close()
	if _, err := ReadFile(context.Background(), srv.Client(), "", srv.URL+"/acme/shop.git", "abc", "compose.yaml", ""); !errors.Is(err, ErrNoFile) {
		t.Fatalf("html page: %v", err)
	}

	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", MaxFileSize+1)))
	}))
	defer big.Close()
	if _, err := ReadFile(context.Background(), big.Client(), "", big.URL+"/acme/shop.git", "abc", "compose.yaml", ""); err == nil || errors.Is(err, ErrNoFile) {
		t.Fatalf("big file: %v", err)
	}
}
