package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChangesCommand(t *testing.T) {
	var last string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last = r.Method + " " + r.URL.String() + " " + string(body)
		if strings.HasSuffix(r.URL.Path, "/discard") {
			_, _ = io.WriteString(w, `{"count":0,"services":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"revision":"r","count":3,"services":[
			{"name":"shared","shared":true,"changes":[{"id":"variable:KEY","kind":"variable","name":"KEY","action":"add","secret":true}]},
			{"name":"web","changes":[{"id":"setting:image","kind":"setting","name":"Image","action":"change","from":"a:1","to":"a:2","by":"ann"},
			 {"id":"variable:OLD","kind":"variable","name":"OLD","action":"remove","from":"1"}],"problem":"no such thing"}],
			"effects":[{"name":"web","deploys":true}]}`)
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "changes", "--project", "shop", "--environment", "qa")
	for _, want := range []string{"shared variables\n  + KEY (secret)", "web\n  ~ Image: a:1 → a:2  [ann]\n  - OLD", "cannot be deployed: no such thing", "web: deploys"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("show: %d, no %q in\n%s", code, want, out)
		}
	}
	if want := "GET /api/v1/projects/shop/changes?check=true&environment=qa "; last != want {
		t.Errorf("asked %q", last)
	}
	if out, code = runCLI(t, srv, "changes", "deploy", "--project", "shop", "--message", "hi"); code != 0 || !strings.Contains(out, "3 changes deployed") || last != `POST /api/v1/projects/shop/changes/deploy {"message":"hi"}` {
		t.Errorf("deploy: %d %s %s", code, out, last)
	}
	if out, code = runCLI(t, srv, "changes", "discard", "--project", "shop", "web"); code != 0 || !strings.Contains(out, "No changes are waiting") || last != `POST /api/v1/projects/shop/changes/discard {"service":"web"}` {
		t.Errorf("discard: %d %s %s", code, out, last)
	}
}

func TestCopyChangesCommand(t *testing.T) {
	var last string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"from":"staging","to":"production","revision":"r","services":[
				{"name":"shared","shared":true,"status":"changed","changes":[{"id":"variable:R","kind":"variable","name":"R","action":"add","to":"eu"}]},
				{"name":"web","status":"changed","secrets":["KEY"],"changes":[{"id":"setting:image","kind":"setting","name":"Image","action":"change","from":"a:1","to":"a:2"},
				 {"id":"variable:OLD","kind":"variable","name":"OLD","action":"remove","from":"1"}]},
				{"name":"worker","status":"new","changes":[]},{"name":"legacy","status":"extra","changes":[]}]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		last = r.URL.String() + " " + string(body)
		_, _ = io.WriteString(w, `{"count":2,"waiting":true,"new":["worker"],"notes":["worker still needs a value for K"]}`)
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "changes", "compare", "--project", "shop", "--from", "staging")
	for _, want := range []string{"~ Image: a:1 → a:2  (setting:image)", "! KEY is a secret production has no value for", "worker (new in production)", "legacy (only in production)"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("compare: %d, no %q in\n%s", code, want, out)
		}
	}
	out, code = runCLI(t, srv, "changes", "copy", "--project", "shop", "--from", "staging", "--wait", "web", "worker", "shared/variable:R")
	if want := `/api/v1/projects/shop/changes/copy?review=auto {"from":"staging","revision":"r","changes":[{"service":"web","change":"setting:image"},{"shared":true,"change":"variable:R"}],"new":["worker"]}`; code != 0 || last != want {
		t.Errorf("copy: %d %s\n%s", code, last, out)
	}
	if !strings.Contains(out, "2 changes copied to production, waiting for review") || !strings.Contains(out, "Note: worker still") {
		t.Errorf("copy: %s", out)
	}
	for _, args := range [][]string{{"legacy"}, {"worker/setting:image"}, {"web/variable:NO"}, {}} {
		if out, code := runCLI(t, srv, append([]string{"changes", "copy", "--project", "shop", "--from", "staging"}, args...)...); code == 0 {
			t.Errorf("copy %q: %s", args, out)
		}
	}
}
