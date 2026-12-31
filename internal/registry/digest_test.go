package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/imageauth"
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

func TestTags(t *testing.T) {
	tagWait = time.Millisecond
	t.Cleanup(func() { tagWait = 10 * time.Second })
	busy := 2
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path + "?" + r.URL.Query().Get("last") {
		case "/v2/acme/web/tags/list?":
			w.Header().Set("Link", `</v2/acme/web/tags/list?last=1.1&n=2>; rel="next"`)
			fmt.Fprint(w, `{"tags": ["1.0", "1.1"]}`)
		case "/v2/acme/web/tags/list?1.1":
			if busy > 0 {
				busy--
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, `{"tags": ["1.2"]}`)
		case "/v2/acme/away/tags/list?":
			w.Header().Set("Link", `<https://example.com/v2/acme/away/tags/list?last=1>; rel="next"`)
			fmt.Fprint(w, `{"tags": ["1"]}`)
		default:
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	d := NewDigests(srv.Client())
	host := strings.TrimPrefix(srv.URL, "https://")
	if got, err := d.Tags(context.Background(), host+"/acme/web:1.0"); err != nil || strings.Join(got, " ") != "1.0 1.1 1.2" {
		t.Errorf("%v %v", got, err)
	}
	for _, repo := range []string{"acme/away", "acme/busy"} {
		if got, err := d.Tags(context.Background(), host+"/"+repo); err == nil {
			t.Errorf("%s: %v", repo, got)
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
	if got, err := d.Digest(ctx, host+"/acme/web:1", nil); err != nil || got != digest {
		t.Errorf("%s, %v", got, err)
	}
	if got, err := d.Digest(ctx, host+"/acme/web:bare", nil); err != nil || got != "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a" {
		t.Errorf("without the header: %s, %v", got, err)
	}
	if _, err := d.Digest(ctx, host+"/acme/web:gone", nil); !errors.Is(err, ErrNoImage) {
		t.Errorf("a tag that is not there: %v", err)
	}
	for image, want := range map[string]string{"/acme/web:broken": "answered 500", "/acme/other:1": "private", "/basic/web:1": "wants a sign-in"} {
		if _, err := d.Digest(ctx, host+image, nil); err == nil || !strings.Contains(err.Error(), want) || errors.Is(err, ErrNoImage) {
			t.Errorf("%s: %v", image, err)
		}
	}
	// Outside tests a name never leads to slipd's own machine.
	if _, err := NewDigests(nil).Digest(ctx, host+"/acme/web:1", nil); err == nil || !strings.Contains(err.Error(), "not an address of a registry") {
		t.Errorf("loopback: %v", err)
	}
}

func TestPorts(t *testing.T) {
	arm, amd, conf := "sha256:"+strings.Repeat("0a", 32), "sha256:"+strings.Repeat("0b", 32), "sha256:"+strings.Repeat("0c", 32)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			fmt.Fprint(w, `{"token": "anyone"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer anyone" {
			w.Header().Set("Www-Authenticate", `Bearer realm="`+srv.URL+`/token"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v2/acme/web/manifests/1":
			fmt.Fprintf(w, `{"manifests":[{"digest":%q,"platform":{"os":"unknown","architecture":"unknown"}},{"digest":%q,"platform":{"os":"linux","architecture":"amd64"}}]}`, arm, amd)
		case "/v2/acme/web/manifests/" + amd:
			fmt.Fprintf(w, `{"config":{"digest":%q}}`, conf)
		case "/v2/acme/web/blobs/" + conf:
			fmt.Fprint(w, `{"config":{"ExposedPorts":{"8080/tcp":{},"53/udp":{}}}}`)
		case "/v2/acme/web/manifests/old":
			fmt.Fprint(w, `{"schemaVersion":1}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	d := NewDigests(srv.Client())
	host := strings.TrimPrefix(srv.URL, "https://")
	for _, image := range []string{"/acme/web:1", "/acme/web:other@" + amd} {
		if got, err := d.Ports(context.Background(), host+image, nil); err != nil || strings.Join(got, " ") != "53/udp 8080/tcp" {
			t.Errorf("%s: %v, %v", image, got, err)
		}
	}
	for image, want := range map[string]string{"/acme/web:gone": "answered 404", "/acme/web:old": "does not say"} {
		if _, err := d.Ports(context.Background(), host+image, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", image, err)
		}
	}
}

// A registry that gives tokens, as GHCR does, and one that takes the
// password itself, as a self-hosted one does.
func TestSignedIn(t *testing.T) {
	digest := "sha256:" + strings.Repeat("2e", 32)
	var tokens *httptest.Server
	tokens = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			user, password, ok := r.BasicAuth()
			switch {
			case !ok:
				fmt.Fprint(w, `{"token": "anyone"}`)
			case user != "bot" || password != "right":
				w.WriteHeader(http.StatusForbidden)
			default:
				fmt.Fprint(w, `{"access_token": "bot"}`)
			}
			return
		}
		auth := r.Header.Get("Authorization")
		switch {
		case auth == "":
			w.Header().Set("Www-Authenticate", `Bearer realm="`+tokens.URL+`/token",service="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
		case auth != "Bearer bot":
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/v2/acme/web/manifests/1":
			w.Header().Set("Docker-Content-Digest", digest)
		case r.URL.Path != "/v2/":
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer tokens.Close()
	basic := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, _ := r.BasicAuth(); user != "bot" || password != "right" {
			w.Header().Set("Www-Authenticate", `Basic realm="Registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Docker-Content-Digest", digest)
	}))
	defer basic.Close()
	ctx := context.Background()
	for name, srv := range map[string]*httptest.Server{"tokens": tokens, "basic": basic} {
		d, host := NewDigests(srv.Client()), strings.TrimPrefix(srv.URL, "https://")
		right := &imageauth.Login{Address: host + "/acme", Username: "bot", Password: "right"}
		wrong := &imageauth.Login{Address: host, Username: "bot", Password: "wr0ng"}
		if err := d.SignIn(ctx, *right); err != nil {
			t.Errorf("%s: sign in: %v", name, err)
		}
		if err := d.SignIn(ctx, *wrong); !errors.Is(err, ErrRefused) || strings.Contains(err.Error(), "wr0ng") {
			t.Errorf("%s: wrong password: %v", name, err)
		}
		if got, err := d.Digest(ctx, host+"/acme/web:1", right); err != nil || got != digest {
			t.Errorf("%s: %s, %v", name, got, err)
		}
		if _, err := d.Digest(ctx, host+"/acme/web:1", nil); err == nil {
			t.Errorf("%s: anyone may read it", name)
		}
	}
	d, host := NewDigests(tokens.Client()), strings.TrimPrefix(tokens.URL, "https://")
	if _, err := d.Digest(ctx, host+"/other/web:1", &imageauth.Login{Address: host, Username: "bot", Password: "right"}); err == nil ||
		!strings.Contains(err.Error(), "bot may not read it") {
		t.Errorf("an image it may not read: %v", err)
	}
	site := httptest.NewTLSServer(http.NotFoundHandler())
	defer site.Close()
	if err := NewDigests(site.Client()).SignIn(ctx, imageauth.Login{Address: strings.TrimPrefix(site.URL, "https://"), Username: "a", Password: "b"}); err == nil ||
		errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "not as a registry") {
		t.Errorf("a web site: %v", err)
	}
}
