package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestMembersCommand(t *testing.T) {
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = append(sent, r.Method+" "+r.URL.Path+" "+string(b))
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/members":
			_, _ = io.WriteString(w, `{"members":[
				{"id":"u1","email":"ada@example.com","role":"owner","totp":true,"all_projects":true,"last_seen_at":"2026-12-12T09:00:00Z"},
				{"id":"u2","email":"bob@example.com","role":"developer","all_projects":false,"projects":["shop","blog"],"must_change_password":true}]}`)
		case "POST /api/v1/members":
			var in map[string]any
			_ = json.Unmarshal(b, &in)
			in["id"] = "u3"
			_ = json.NewEncoder(w).Encode(in)
		case "PUT /api/v1/members/u2":
			_, _ = w.Write(b)
		case "POST /api/v1/members/u2/password", "DELETE /api/v1/members/u2/totp", "DELETE /api/v1/members/u2":
			w.WriteHeader(http.StatusNoContent)
		case "GET /api/v1/team":
			_, _ = io.WriteString(w, `{"require_totp":false}`)
		case "PUT /api/v1/team":
			_, _ = w.Write(b)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	last := func() string { return sent[len(sent)-1] }

	out, code := runCLI(t, srv, "members")
	if code != 0 || !regexp.MustCompile(`bob@example.com\s+developer\s+shop,blog\s+off\s+-\s+temporary password`).MatchString(out) ||
		!regexp.MustCompile(`ada@example.com\s+owner\s+all\s+app\s+-`).MatchString(out) {
		t.Fatalf("list (%d):\n%s", code, out)
	}

	out, code = runCLI(t, srv, "members", "add", "--role", "viewer", "--projects", "shop, blog", "cy@example.com")
	pw := regexp.MustCompile(`(?m)^  ([a-z2-9]{4}-){3}[a-z2-9]{4}$`).FindString(out)
	if code != 0 || pw == "" || !strings.Contains(out, "Added cy@example.com as viewer") {
		t.Fatalf("add (%d):\n%s", code, out)
	}
	var add map[string]any
	_ = json.Unmarshal([]byte(strings.SplitN(last(), " ", 3)[2]), &add)
	if add["password"] != strings.TrimSpace(pw) || add["role"] != "viewer" || add["all_projects"] != false {
		t.Errorf("add sent %v", add)
	}
	if out, _ := runCLI(t, srv, "members", "add", "dee@example.com"); !strings.Contains(out, "as developer") ||
		!strings.Contains(last(), `"all_projects":true`) {
		t.Errorf("add without flags: %s, sent %s", out, last())
	}

	if out, code := runCLI(t, srv, "members", "set", "--all-projects", "BOB@example.com"); code != 0 ||
		!strings.Contains(out, "bob@example.com is now developer, in every project") ||
		last() != `PUT /api/v1/members/u2 {"all_projects":true,"projects":[],"role":"developer"}` {
		t.Errorf("set (%d): %s, sent %q", code, out, last())
	}
	if out, code := runCLI(t, srv, "members", "set", "--role", "viewer", "--projects", "a", "--all-projects", "bob@example.com"); code == 0 {
		t.Errorf("set with both: %s", out)
	}
	if out, code := runCLI(t, srv, "members", "password", "bob@example.com"); code != 0 || !strings.Contains(out, "signed out everywhere") ||
		!strings.HasPrefix(last(), "POST /api/v1/members/u2/password") {
		t.Errorf("password (%d): %s", code, out)
	}
	if _, code := runCLI(t, srv, "members", "reset-2fa", "bob@example.com"); code != 0 || !strings.HasPrefix(last(), "DELETE /api/v1/members/u2/totp") {
		t.Errorf("reset-2fa (%d): %s", code, last())
	}
	if _, code := runCLI(t, srv, "members", "rm", "bob@example.com"); code != 0 || !strings.HasPrefix(last(), "DELETE /api/v1/members/u2 ") {
		t.Errorf("rm (%d): %s", code, last())
	}
	if out, code := runCLI(t, srv, "members", "rm", "zed@example.com"); code == 0 || !strings.Contains(out, "no member has the email zed@example.com") {
		t.Errorf("rm unknown (%d): %s", code, out)
	}
	if out, _ := runCLI(t, srv, "members", "require-2fa"); !strings.Contains(out, "each member's choice") {
		t.Errorf("require-2fa: %s", out)
	}
	if out, _ := runCLI(t, srv, "members", "require-2fa", "on"); !strings.Contains(out, "Everyone must") || last() != `PUT /api/v1/team {"require_totp":true}` {
		t.Errorf("require-2fa on: %s, sent %q", out, last())
	}
}
