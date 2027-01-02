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
			fmt.Fprint(w, `{"templates":[{"name":"directus","title":"Directus","category":"CMS","description":"Headless CMS.","tier":"verified"},
				{"name":"ghost","title":"Ghost","category":"CMS","description":"Blog.","tier":"community","catalogue":"dokforge"}]}`)
		case "/api/v1/templates/ghost":
			if r.URL.Query().Get("catalogue") != "dokforge" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"name":"ghost","title":"Ghost","description":"Blog.","tier":"community","catalogue":"dokforge","source":"Converted from Coolify's templates",
				"images":["ghost:6"],"volumes":["ghost-content:/var/lib/ghost/content"],"ports":["ghost:2368"],"services":["ghost"],"file":"[services.ghost]\n",
				"inputs":[{"key":"domain","label":"Domain","kind":"domain"}]}`)
		case "/api/v1/projects/cms/templates/ghost":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"stack":{"project":"cms","environment":"production","name":"ghost","kind":"dokforge","services":["ghost"],"warnings":[],"removed":[]},"notes":"","credentials":[]}`)
		case "/api/v1/template-catalogues", "/api/v1/template-catalogues/refresh":
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/template-catalogues" {
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"id":"acme","title":"Acme","url":"https://example.com/index.json","enabled":true,"templates":2}`)
				return
			}
			fmt.Fprint(w, `{"catalogues":[{"id":"dokforge","title":"DokForge","url":"https://raw.example/index.json","enabled":true,"builtin":true,"templates":183,"fetched_at":"2026-12-12T12:00:00Z"},
				{"id":"acme","title":"Acme","url":"https://example.com/index.json","enabled":true,"templates":0,"error":"it answered 404 Not Found"}]}`)
		case "/api/v1/template-catalogues/acme":
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			fmt.Fprint(w, `{"id":"acme","title":"Acme","url":"https://example.com/index.json","enabled":false}`)
		case "/api/v1/templates/directus":
			fmt.Fprint(w, `{"name":"directus","title":"Directus","description":"Headless CMS.","website":"https://directus.io",
				"services":["directus"],"databases":["directus-db"],"file":"[services.directus]\n",
				"inputs":[{"key":"domain","label":"Domain","kind":"domain"},{"key":"admin_email","label":"Admin email","kind":"email"}]}`)
		case "/api/v1/projects/cms/templates/directus":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"stack":{"project":"cms","environment":"production","name":"directus","kind":"dokforge","services":["directus","directus-db"],"warnings":[],"removed":[]},
				"notes":"Open https://cms.example.com","credentials":[{"service":"directus","key":"ADMIN_PASSWORD","value":"s3cret"}]}`)
		case "/api/v1/projects/cms/template":
			if r.Method == http.MethodPost {
				fmt.Fprint(w, `{"name":"cms"}`)
				return
			}
			fmt.Fprint(w, `{"name":"cms","title":"Cms","category":"Other","services":["web"],"domains":["cms.example.com"],"notes":["The cron jobs of web."],
				"values":[{"service":"web","key":"KEY","secret":true,"choice":"new"},{"service":"web","key":"MODE","value":"x","choice":"keep"}]}`)
		case "/api/v1/own-templates/cms":
			w.WriteHeader(http.StatusNoContent)
		case "/api/v1/projects/cms/stacks/wiki":
			fmt.Fprint(w, `{"project":"cms","environment":"production","name":"wiki","kind":"dokforge","services":["wiki"],"warnings":[],"removed":[],"update":true}`)
		case "/api/v1/projects/cms/stacks/wiki/update":
			if r.Method == http.MethodPost {
				fmt.Fprint(w, `{"project":"cms","environment":"production","name":"wiki","kind":"dokforge","services":["wiki"],"warnings":[],"removed":[]}`)
				return
			}
			fmt.Fprint(w, `{"title":"Wiki","revision":"r1","asks":[{"key":"mail","label":"Email"}],"notes":["Move the database yourself."],"services":[
				{"name":"wiki","changes":[{"kind":"setting","name":"Image","action":"change","from":"wiki:1","to":"wiki:2"}],"kept":[{"kind":"variable","name":"LEVEL","action":"change","from":"warn","to":"debug"}]},
				{"name":"worker","new":true,"runs":"wiki:2","changes":[],"kept":[]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if out, code := runCLI(t, srv, "templates"); code != 0 || !strings.Contains(out, "directus        verified  CMS") || !strings.Contains(out, "dokforge/ghost  untested  CMS") {
		t.Fatalf("ls: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "templates", "ls", "--verified"); code != 0 || strings.Contains(out, "ghost") {
		t.Fatalf("ls --verified: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "templates", "show", "dokforge/ghost"); code != 0 || !strings.Contains(out, "Untested community template") ||
		!strings.Contains(out, "Images:  ghost:6") || !strings.Contains(out, "ghost-content:/var/lib/ghost/content") {
		t.Fatalf("show community: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "templates", "deploy", "--project", "cms", "--domain", "blog.example.com", "dokforge/ghost"); code == 0 ||
		!strings.Contains(out, "--untested") || strings.HasPrefix(gotPath, "POST") {
		t.Fatalf("community deploy without --untested: %d %s %s", code, gotPath, out)
	}
	if out, code := runCLI(t, srv, "templates", "deploy", "--project", "cms", "--domain", "blog.example.com", "--untested", "dokforge/ghost"); code != 0 ||
		gotPath != "POST /api/v1/projects/cms/templates/ghost?catalogue=dokforge" {
		t.Fatalf("community deploy: %d %s %s", code, gotPath, out)
	}
	if out, code := runCLI(t, srv, "templates", "catalogues"); code != 0 || !strings.Contains(out, "dokforge  on     183") || !strings.Contains(out, "acme: last fetch failed") {
		t.Fatalf("catalogues: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "templates", "catalogues", "add", "--token", "tk", "acme", "https://example.com/index.json"); code != 0 ||
		gotPath != "POST /api/v1/template-catalogues" || gotBody["token"] != "tk" || gotBody["title"] != "acme" {
		t.Fatalf("add: %d %s %v %s", code, gotPath, gotBody, out)
	}
	if _, code := runCLI(t, srv, "templates", "catalogues", "off", "acme"); code != 0 || gotPath != "PUT /api/v1/template-catalogues/acme" || gotBody["enabled"] != false {
		t.Fatalf("off: %d %s %v", code, gotPath, gotBody)
	}
	if _, code := runCLI(t, srv, "templates", "catalogues", "refresh", "acme"); code != 0 || gotPath != "POST /api/v1/template-catalogues/refresh?id=acme" {
		t.Fatalf("refresh: %d %s", code, gotPath)
	}
	if out, code := runCLI(t, srv, "templates", "catalogues", "rm", "acme"); code != 0 || gotPath != "DELETE /api/v1/template-catalogues/acme" || !strings.Contains(out, "Removed") {
		t.Fatalf("rm: %d %s %s", code, gotPath, out)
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
	out, code = runCLI(t, srv, "templates", "update", "--project", "cms", "wiki")
	if code != 0 || strings.HasPrefix(gotPath, "POST") {
		t.Fatalf("update shown: %d %s %s", code, gotPath, out)
	}
	for _, want := range []string{"~ Image: wiki:1 → wiki:2", "worker, new, runs wiki:2", "LEVEL of wiki", "Move the database yourself.", "needs --set mail=", "Nothing was changed."} {
		if !strings.Contains(out, want) {
			t.Errorf("update output lacks %q:\n%s", want, out)
		}
	}
	if out, code := runCLI(t, srv, "templates", "update", "--project", "cms", "--yes", "--set", "mail=a@b.co", "wiki"); code != 0 ||
		gotPath != "POST /api/v1/projects/cms/stacks/wiki/update" || gotBody["revision"] != "r1" {
		t.Fatalf("update: %d %s %v %s", code, gotPath, gotBody, out)
	}
	if out, code := runCLI(t, srv, "templates", "save", "--project", "cms"); code != 0 || gotPath != "GET /api/v1/projects/cms/template" ||
		!strings.Contains(out, "Makes anew: web.KEY") || !strings.Contains(out, "Nothing was saved") {
		t.Fatalf("save shown: %d %s %s", code, gotPath, out)
	}
	if out, code := runCLI(t, srv, "templates", "save", "--project", "cms", "--title", "Site", "--ask", "web.KEY", "--yes"); code != 0 ||
		gotPath != "POST /api/v1/projects/cms/template" || gotBody["title"] != "Site" || gotBody["choices"].(map[string]any)["web.KEY"] != "ask" ||
		gotBody["choices"].(map[string]any)["web.MODE"] != "keep" {
		t.Fatalf("save: %d %s %v %s", code, gotPath, gotBody, out)
	}
	if out, code := runCLI(t, srv, "templates", "save", "--project", "cms", "--ask", "web.OTHER"); code == 0 || !strings.Contains(out, "no variable web.OTHER") {
		t.Fatalf("save an unknown variable: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "templates", "rm", "own/cms"); code != 0 || gotPath != "DELETE /api/v1/own-templates/cms" {
		t.Fatalf("rm: %d %s %s", code, gotPath, out)
	}
	if out, code := runCLI(t, srv, "templates", "deploy", "--set", "nonsense", "directus"); code == 0 || !strings.Contains(out, "not KEY=VALUE") {
		t.Fatalf("bad --set: %d %s", code, out)
	}
}
