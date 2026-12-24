package webui

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandler(t *testing.T) {
	h := handler(fstest.MapFS{
		"index.html":      {Data: []byte("<html>app</html>")},
		"assets/app-1.js": {Data: []byte("console.log(1)")},
		"favicon.svg":     {Data: []byte("<svg/>")},
	})
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	for _, path := range []string{"/", "/index.html", "/p/default/web", "/settings"} {
		rec := get(path)
		if rec.Code != http.StatusOK || rec.Body.String() != "<html>app</html>" || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q %q", path, rec.Code, rec.Body, rec.Header().Get("Cache-Control"))
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: no CSP", path)
		}
	}
	if rec := get("/assets/app-1.js"); rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("asset: %d %v", rec.Code, rec.Header())
	}
	if rec := get("/favicon.svg"); rec.Code != http.StatusOK || rec.Body.String() != "<svg/>" {
		t.Errorf("favicon: %d", rec.Code)
	}
	if rec := get("/assets/missing.js"); rec.Code != http.StatusNotFound {
		t.Errorf("missing asset: %d", rec.Code)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", rec.Code)
	}
}

func TestGzipped(t *testing.T) {
	script := strings.Repeat("console.log(1);", 200)
	h := handler(fstest.MapFS{"assets/app-1.js": {Data: []byte(script)}, "assets/a.woff2": {Data: []byte("font")}})
	get := func(path, accept string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Encoding", accept)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for range 2 {
		rec := get("/assets/app-1.js", "br, gzip")
		z, err := gzip.NewReader(rec.Body)
		if err != nil || rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Fatalf("%v %v", err, rec.Header())
		}
		if got, err := io.ReadAll(z); err != nil || string(got) != script {
			t.Fatalf("%q %v", got, err)
		}
	}
	if rec := get("/assets/app-1.js", ""); rec.Body.String() != script || rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Vary") == "" {
		t.Errorf("without gzip: %v", rec.Header())
	}
	if rec := get("/assets/a.woff2", "gzip"); rec.Body.String() != "font" || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("font: %v", rec.Header())
	}
}

func TestNotBuilt(t *testing.T) {
	rec := httptest.NewRecorder()
	handler(fstest.MapFS{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), "make web") {
		t.Fatalf("%s", rec.Body)
	}
}

func TestFormTargets(t *testing.T) {
	rec := httptest.NewRecorder()
	handler(fstest.MapFS{}, GitHub).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/settings", nil))
	if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "form-action 'self' https://github.com;") {
		t.Fatalf("CSP %q", got)
	}
}
