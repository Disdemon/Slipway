package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSplitImage(t *testing.T) {
	for in, want := range map[string]string{
		"nginx":                             "registry-1.docker.io library/nginx latest",
		"acme/web:1.2":                      "registry-1.docker.io acme/web 1.2",
		"docker.io/library/redis:8":         "registry-1.docker.io library/redis 8",
		"ghcr.io/acme/shop/web":             "ghcr.io acme/shop/web latest",
		"localhost:5000/web:3":              "localhost:5000 web 3",
		"registry.acme.com:5000/a/b":        "registry.acme.com:5000 a/b latest",
		"ghcr.io/acme/web:1@sha256:abcdef0": "ghcr.io acme/web 1",
	} {
		host, repo, tag := splitImage(in)
		if got := host + " " + repo + " " + tag; got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestDigest(t *testing.T) {
	digest := "sha256:" + strings.Repeat("1f", 32)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if r.URL.Query().Get("scope") != "repository:acme/web:pull" || r.URL.Query().Get("service") != "reg" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"token": "anyone"}`)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/basic/"):
			w.Header().Set("Www-Authenticate", `Basic realm="x"`)
			w.WriteHeader(http.StatusUnauthorized)
		case r.Header.Get("Authorization") != "Bearer anyone":
			w.Header().Set("Www-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg",scope="repository:acme/web:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/v2/acme/web/manifests/1":
			if !strings.Contains(strings.Join(r.Header.Values("Accept"), ","), "image.index") {
				t.Error("does not ask for images of several platforms")
			}
			w.Header().Set("Docker-Content-Digest", digest)
		case r.URL.Path == "/v2/acme/web/manifests/bare":
			// A registry that leaves the header out: the content says it.
			fmt.Fprint(w, "{}")
		case r.URL.Path == "/v2/acme/web/manifests/broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	d := NewDigests(srv.Client())
	host := strings.TrimPrefix(srv.URL, "https://")
	ctx := context.Background()
	if got, err := d.Digest(ctx, host+"/acme/web:1"); err != nil || got != digest {
		t.Errorf("%s, %v", got, err)
	}
	if got, err := d.Digest(ctx, host+"/acme/web:bare"); err != nil || got != "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a" {
		t.Errorf("without the header: %s, %v", got, err)
	}
	if _, err := d.Digest(ctx, host+"/acme/web:gone"); !errors.Is(err, ErrNoImage) {
		t.Errorf("a tag that is not there: %v", err)
	}
	for image, want := range map[string]string{"/acme/web:broken": "answered 500", "/acme/other:1": "private", "/basic/web:1": "wants a sign-in"} {
		if _, err := d.Digest(ctx, host+image); err == nil || !strings.Contains(err.Error(), want) || errors.Is(err, ErrNoImage) {
			t.Errorf("%s: %v", image, err)
		}
	}
	// Outside tests a name never leads to slipd's own machine.
	if _, err := NewDigests(nil).Digest(ctx, host+"/acme/web:1"); err == nil || !strings.Contains(err.Error(), "not an address of a registry") {
		t.Errorf("loopback: %v", err)
	}
}
