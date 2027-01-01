package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/files"
)

func TestFiles(t *testing.T) {
	cp := &fakeControlPlane{}
	srv := httptest.NewServer(NewHandler(cp, Options{Auth: teamAuth(), Log: slog.New(slog.DiscardHandler)}))
	defer srv.Close()
	call := func(cookie, method, path, kind, body string) (*http.Response, string, error) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+"/api/v1/projects/shop/services/web/files"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", SessionCookie+"="+cookie)
		req.Header.Set("X-Dokforge-Request", "1")
		req.Header.Set("Content-Type", kind)
		res, err := srv.Client().Do(req)
		if err != nil {
			return &http.Response{}, "", err
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		return res, string(b), err
	}
	const js, raw = "application/json", "application/octet-stream"

	for _, c := range [][2]string{{"GET", ""}, {"GET", "/content"}, {"PUT", "/content"}, {"POST", "/upload"}, {"GET", "/download"}, {"POST", "/change"}} {
		if res, _, _ := call("c-viewer", c[0], c[1], js, `{}`); res.StatusCode != http.StatusForbidden {
			t.Errorf("a viewer, %s %s: %d", c[0], c[1], res.StatusCode)
		}
	}
	if res, body, _ := call("c-dev", "GET", "?path=/srv", js, ""); res.StatusCode != 200 || !strings.Contains(body, `"path":"/srv"`) || !strings.Contains(body, "app.conf") {
		t.Errorf("list: %d %s", res.StatusCode, body)
	}
	if res, body, _ := call("c-dev", "GET", "/content?path=/etc/app.conf", js, ""); res.StatusCode != 200 || !strings.Contains(body, "s3cret") {
		t.Errorf("read: %d %s", res.StatusCode, body)
	}
	if res, body, _ := call("c-dev", "PUT", "/content", js, `{"path":"/etc/app.conf","text":"s3cret","version":"6 1"}`); res.StatusCode != 200 || body != "{\"version\":\"7 2\"}\n" || cp.file != "/etc/app.conf 6 1 6 s3cret" {
		t.Errorf("save: %d %s %q", res.StatusCode, body, cp.file)
	}
	if res, _, _ := call("c-dev", "PUT", "/content", js, `{"path":"/a","version":"any","text":"`+strings.Repeat("x", files.MaxText+1)+`"}`); res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("a long text: %d", res.StatusCode)
	}
	// What cannot be read as a request is not in the log either.
	if res, _, _ := call("c-dev", "PUT", "/content", js, `{"path":"/a","content":"s3cret"}`); res.StatusCode != http.StatusBadRequest {
		t.Errorf("an unknown field: %d", res.StatusCode)
	}
	if res, _, _ := call("c-dev", "POST", "/upload?path=/srv/logo.png", raw, "s3cret"); res.StatusCode != 200 || cp.file != "/srv/logo.png new 6 s3cret" {
		t.Errorf("upload: %d %q", res.StatusCode, cp.file)
	}
	if res, _, _ := call("c-dev", "POST", "/upload?path=/srv/logo.png&replace=true", raw, ""); res.StatusCode != 200 || cp.file != "/srv/logo.png any 0 " {
		t.Errorf("replace: %d %q", res.StatusCode, cp.file)
	}
	res, body, err := call("c-dev", "GET", "/download?path=/srv/gr%C3%BC%C3%9Fe%22.html", js, "")
	if err != nil || body != "s3cret" || res.ContentLength != 6 || res.Header.Get("Content-Type") != raw || res.Header.Get("Content-Disposition") != "attachment; filename*=utf-8''gr%C3%BC%C3%9Fe%22.html" {
		t.Errorf("download: %v %q %v", err, body, res.Header)
	}
	if res, body, err = call("c-dev", "GET", "/download?path=/srv", js, ""); err != nil || body != "s3cret" || res.Header.Get("Content-Disposition") != "attachment; filename=srv.tar.gz" {
		t.Errorf("a folder: %v %q %v", err, body, res.Header)
	}
	if res, _, _ := call("c-dev", "POST", "/change", js, `{"action":"move","path":"/a","to":"/b"}`); res.StatusCode != http.StatusNoContent || cp.file != "move /a /b" {
		t.Errorf("move: %d %q", res.StatusCode, cp.file)
	}

	// A download that breaks off does not look whole, and is in the log.
	cp.fileErr = &files.Error{Code: files.CodeFailed, Message: "the download was cut off"}
	if _, _, err = call("c-dev", "GET", "/download?path=/srv", js, ""); err == nil {
		t.Error("a broken download looks whole")
	}
	srv.Close() // waits for the last request
	if e := cp.audits[len(cp.audits)-1]; e.Action != "service.file.download" || !strings.Contains(string(e.Details), `"cut_off":true`) {
		t.Errorf("the last entry: %s %s", e.Action, e.Details)
	}

	var log strings.Builder
	actions := map[string]bool{}
	for _, e := range cp.audits {
		actions[e.Action] = true
		log.Write(e.Details)
	}
	for _, a := range []string{"view", "save", "upload", "download", "change"} {
		if !actions["service.file."+a] {
			t.Errorf("%s is not in the audit log: %v", a, actions)
		}
	}
	if strings.Contains(log.String(), "s3cret") {
		t.Errorf("the audit log holds a file's text: %s", log.String())
	}
	for _, want := range []string{"/etc/app.conf", "/srv/logo.png", `"action":"move"`, `"to":"/b"`} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the audit log does not say %s: %s", want, log.String())
		}
	}
}
