package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTemplatesCommands(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.RequestURI()
		gotBody = nil
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &gotBody)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/templates":
			fmt.Fprint(w, `{"templates":[{"name":"directus","title":"Directus","category":"CMS","description":"Headless CMS."}]}`)
		case "/api/v1/templates/directus":
			fmt.Fprint(w, `{"name":"directus","title":"Directus","description":"Headless CMS.","website":"https://directus.io",
				"services":["directus"],"databases":["directus-db"],"file":"[services.directus]\n",
				"inputs":[{"key":"domain","label":"Domain","kind":"domain"},{"key":"admin_email","label":"Admin email","kind":"email"}]}`)
		case "/api/v1/projects/cms/templates/directus":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"stack":{"project":"cms","environment":"production","name":"directus","kind":"slipway","services":["directus","directus-db"],"warnings":[],"removed":[]},
				"notes":"Open https://cms.example.com","credentials":[{"service":"directus","key":"ADMIN_PASSWORD","value":"s3cret"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if out, code := runCLI(t, srv, "templates"); code != 0 || !strings.Contains(out, "directus  CMS") {
		t.Fatalf("ls: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "templates", "show", "directus"); code != 0 || !strings.Contains(out, "--set admin_email=...") ||
		!strings.Contains(out, "Databases: directus-db") || !strings.Contains(out, "[services.directus]") {
		t.Fatalf("show: %d %s", code, out)
	}
	out, code := runCLI(t, srv, "templates", "deploy", "--project", "cms", "--domain", "cms.example.com", "--set", "admin_email=me@example.com", "directus")
	if code != 0 || gotPath != "POST /api/v1/projects/cms/templates/directus" {
		t.Fatalf("deploy: %d %s %s", code, gotPath, out)
	}
	if in := gotBody["inputs"].(map[string]any); in["domain"] != "cms.example.com" || in["admin_email"] != "me@example.com" || gotBody["environment"] != nil {
		t.Fatalf("body %v", gotBody)
	}
	for _, want := range []string{"Stack cms/directus applied: directus, directus-db", "shown this once", "directus ADMIN_PASSWORD=s3cret", "Open https://cms.example.com"} {
		if !strings.Contains(out, want) {
			t.Errorf("deploy output lacks %q:\n%s", want, out)
		}
	}
	if out, code := runCLI(t, srv, "templates", "deploy", "--set", "nonsense", "directus"); code == 0 || !strings.Contains(out, "not KEY=VALUE") {
		t.Fatalf("bad --set: %d %s", code, out)
	}
}
