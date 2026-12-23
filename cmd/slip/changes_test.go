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
