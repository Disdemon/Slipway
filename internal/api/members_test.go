package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

func teamAuth() *fakeAuth {
	f := newFakeAuth()
	f.users = map[string]state.User{
		"c-admin":   {ID: "usr_a", Email: "admin@example.com", Role: state.RoleAdmin, AllProjects: true, TOTP: true},
		"c-dev":     {ID: "usr_d", Email: "dev@example.com", Role: state.RoleDeveloper, AllProjects: true},
		"c-shopdev": {ID: "usr_s", Email: "shop@example.com", Role: state.RoleDeveloper, Projects: []string{"shop"}},
		"c-viewer":  {ID: "usr_v", Email: "viewer@example.com", Role: state.RoleViewer, AllProjects: true},
		"c-new":     {ID: "usr_n", Email: "new@example.com", Role: state.RoleDeveloper, AllProjects: true, MustChangePassword: true},
	}
	return f
}

func TestRolesOnRoutes(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth()})
	svc := `{"image":"nginx"}`
	for _, c := range []struct {
		cookie, method, path, body string
		want                       int
	}{
		// Viewers look.
		{"c-viewer", "GET", "/api/v1/projects", "", 200},
		{"c-viewer", "GET", "/api/v1/services", "", 200},
		{"c-viewer", "GET", "/api/v1/projects/default/services/web/shell", "", 403},
		{"c-shopdev", "GET", "/api/v1/projects/default/services/web/shell", "", 404},
		{"c-viewer", "GET", "/api/v1/projects/default/services/web/crons", "", 200},
		{"c-viewer", "POST", "/api/v1/projects/default/services/web/crons/report/run", "", 403},
		{"c-viewer", "DELETE", "/api/v1/projects/default/services/web/crons/report", "", 403},
		{"c-dev", "POST", "/api/v1/projects/default/services/web/crons/report/run", "", 202},
		{"c-viewer", "GET", "/api/v1/projects/default/services/web/logs?lines=5", "", 0},
		{"c-viewer", "PUT", "/api/v1/projects/default/services/web", svc, 403},
		{"c-viewer", "POST", "/api/v1/projects/default/services/web/redeploy", "", 403},
		{"c-viewer", "GET", "/api/v1/projects/default/services/web/webhook", "", 403},
		{"c-viewer", "POST", "/api/v1/tokens", `{"name":"ci"}`, 201},
		{"c-viewer", "GET", "/api/v1/audit", "", 403},
		// Developers ship apps.
		{"c-dev", "PUT", "/api/v1/projects/default/services/web", svc, 200},
		{"c-dev", "PUT", "/api/v1/projects/default/services/web/env", `{"env":{"A":"1"}}`, 0},
		{"c-dev", "GET", "/api/v1/projects/default/services/web/webhook", "", 200},
		{"c-dev", "POST", "/api/v1/projects/shop/eject", `{}`, 200},
		{"c-dev", "POST", "/api/v1/projects/shop/eject", `{"with_secrets":true}`, 403},
		{"c-dev", "POST", "/api/v1/projects", `{"name":"newone"}`, 201},
		// ... but don't run the place.
		{"c-dev", "DELETE", "/api/v1/projects/shop", "", 403},
		{"c-dev", "POST", "/api/v1/join-tokens", `{}`, 403},
		{"c-dev", "DELETE", "/api/v1/nodes/node-1", "", 403},
		{"c-dev", "GET", "/api/v1/smtp", "", 403},
		{"c-dev", "GET", "/api/v1/alert-channels", "", 403},
		// Alert rules: everyone's are for Admins, a project's for whoever
		// ships it.
		{"c-dev", "PUT", "/api/v1/alert-rules/disk_full", `{"threshold":80}`, 403},
		{"c-dev", "DELETE", "/api/v1/alert-rules/disk_full", "", 403},
		{"c-viewer", "GET", "/api/v1/projects/default/alert-rules", "", 200},
		{"c-viewer", "PUT", "/api/v1/projects/default/alert-rules/memory_high", `{"threshold":80}`, 403},
		{"c-viewer", "DELETE", "/api/v1/projects/default/alert-rules/memory_high", "", 403},
		{"c-dev", "PUT", "/api/v1/projects/default/alert-rules/memory_high", `{"threshold":80}`, 200},
		{"c-shopdev", "GET", "/api/v1/projects/default/alert-rules", "", 404},
		{"c-shopdev", "PUT", "/api/v1/projects/default/alert-rules/memory_high", `{"enabled":false}`, 404},
		{"c-dev", "PUT", "/api/v1/backup-storage", `{}`, 403},
		{"c-dev", "GET", "/api/v1/members", "", 403},
		{"c-dev", "POST", "/api/v1/upgrade", `{}`, 403},
		{"c-dev", "GET", "/api/v1/control-plane-backup", "", 403},
		{"c-dev", "GET", "/api/v1/projects/default/services/db/backups/1/download", "", 403},
		{"c-dev", "PUT", "/api/v1/projects/default/services/db/public", `{"enabled":true}`, 403},
		// Settings everyday pages read stay open.
		{"c-dev", "GET", "/api/v1/backup-storage", "", 200},
		{"c-dev", "GET", "/api/v1/ai", "", 200},
		// A Developer limited to shop.
		{"c-shopdev", "PUT", "/api/v1/projects/default/services/web", svc, 404},
		{"c-shopdev", "GET", "/api/v1/projects/default/services", "", 404},
		{"c-shopdev", "POST", "/api/v1/projects/shop/eject", `{}`, 200},
		{"c-shopdev", "POST", "/api/v1/projects", `{"name":"newone"}`, 403},
		{"c-dev", "PUT", "/api/v1/projects/default/secret-store", `{}`, 403},
		{"c-dev", "DELETE", "/api/v1/projects/default/secret-store", "", 403},
		{"c-viewer", "POST", "/api/v1/projects/default/secret-store/sync", "", 403},
		{"c-shopdev", "POST", "/api/v1/projects/default/secret-store/sync", "", 404},
		{"c-dev", "POST", "/api/v1/projects/default/secret-store/sync", "", 404}, // there is none
		// Admins run it.
		{"c-admin", "PUT", "/api/v1/projects/default/secret-store", `{"address":"https://app.infisical.com"}`, 200},
		{"c-admin", "GET", "/api/v1/audit", "", 200},
		{"c-admin", "GET", "/api/v1/members", "", 200},
		{"c-admin", "POST", "/api/v1/projects/shop/eject", `{"with_secrets":true}`, 200},
		{"c-admin", "DELETE", "/api/v1/projects/shop", "", 204},
		{"c-admin", "PUT", "/api/v1/projects/default/services/db/public", `{"enabled":true}`, 200},
	} {
		rec := browser(t, h, c.method, c.path, c.body, c.cookie, true)
		if c.want == 0 {
			if rec.Code == 403 || rec.Code == 404 {
				t.Errorf("%s %s %s = %d %s, want allowed", c.cookie, c.method, c.path, rec.Code, rec.Body)
			}
			continue
		}
		if rec.Code != c.want {
			t.Errorf("%s %s %s = %d %s, want %d", c.cookie, c.method, c.path, rec.Code, rec.Body, c.want)
		}
	}
}

func TestLimitedListsAndEvents(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth()})
	// The fake has one project, default, with one service, default/web.
	for cookie, want := range map[string]int{"c-dev": 1, "c-shopdev": 0} {
		var got struct {
			Projects []state.Project `json:"projects"`
			Services []struct{}      `json:"services"`
		}
		_ = json.Unmarshal(browser(t, h, "GET", "/api/v1/projects", "", cookie, true).Body.Bytes(), &got)
		_ = json.Unmarshal(browser(t, h, "GET", "/api/v1/services", "", cookie, true).Body.Bytes(), &got)
		if len(got.Projects) != want || len(got.Services) != want {
			t.Errorf("%s sees %d projects and %d services, want %d", cookie, len(got.Projects), len(got.Services), want)
		}
	}
}

func TestPasswordAndTOTPGates(t *testing.T) {
	f := teamAuth()
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: f})

	// A temporary password must be changed before anything else.
	rec := browser(t, h, "GET", "/api/v1/projects", "", "c-new", true)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), `"gate":"password"`) {
		t.Fatalf("projects with a temporary password = %d %s", rec.Code, rec.Body)
	}
	rec = browser(t, h, "GET", "/api/v1/auth/session", "", "c-new", true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"must_change_password":true`) {
		t.Fatalf("session = %d %s", rec.Code, rec.Body)
	}
	if rec := browser(t, h, "POST", "/api/v1/auth/password", `{"current_password":"wrong","password":"a new password here"}`, "c-new", true); rec.Code != 400 {
		t.Fatalf("wrong current password = %d %s", rec.Code, rec.Body)
	}
	rec = browser(t, h, "POST", "/api/v1/auth/password", `{"current_password":"`+testPass+`","password":"a new password here"}`, "c-new", true)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"must_change_password":true`) {
		t.Fatalf("change password = %d %s", rec.Code, rec.Body)
	}
	if !slices.Contains(f.calls, "change new@example.com keep c-new") {
		t.Fatalf("calls %v", f.calls)
	}
	for _, e := range cp.audits {
		if strings.Contains(string(e.Details), testPass) || strings.Contains(string(e.Details), "a new password here") {
			t.Errorf("a password is in the audit details of %s: %s", e.Action, e.Details)
		}
	}

	// The team requires two-factor sign-in.
	f.requireTOTP = true
	rec = browser(t, h, "GET", "/api/v1/projects", "", "c-dev", true)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), `"gate":"totp"`) {
		t.Fatalf("projects without two-factor = %d %s", rec.Code, rec.Body)
	}
	if rec := browser(t, h, "GET", "/api/v1/auth/totp", "", "c-dev", true); rec.Code == 403 {
		t.Fatalf("two-factor setup refused: %s", rec.Body)
	}
	rec = browser(t, h, "GET", "/api/v1/auth/session", "", "c-dev", true)
	if !strings.Contains(rec.Body.String(), `"totp_setup_required":true`) {
		t.Fatalf("session = %s", rec.Body)
	}
	if rec := browser(t, h, "GET", "/api/v1/audit", "", "c-admin", true); rec.Code != 200 {
		t.Fatalf("an Admin with two-factor on = %d %s", rec.Code, rec.Body)
	}
}

func TestMemberRoutes(t *testing.T) {
	f := teamAuth()
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: f})
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/v1/members", `{"email":"x@example.com","password":"temporary-pass-1","role":"viewer"}`, http.StatusCreated},
		{"PUT", "/api/v1/members/usr_v", `{"role":"developer","all_projects":true}`, http.StatusOK},
		{"PUT", "/api/v1/members/usr_owner", `{"role":"viewer","all_projects":true}`, http.StatusBadRequest},
		{"POST", "/api/v1/members/usr_v/password", `{"password":"temporary-pass-2"}`, http.StatusOK},
		{"DELETE", "/api/v1/members/usr_v/totp", "", http.StatusNoContent},
		{"DELETE", "/api/v1/members/usr_v", "", http.StatusNoContent},
		{"DELETE", "/api/v1/members/usr_gone", "", http.StatusNotFound},
		{"PUT", "/api/v1/team", `{"require_totp":true}`, http.StatusOK},
	} {
		if rec := browser(t, h, c.method, c.path, c.body, "c-admin", true); rec.Code != c.want {
			t.Errorf("%s %s = %d %s, want %d", c.method, c.path, rec.Code, rec.Body, c.want)
		}
	}
	want := []string{"add x@example.com viewer", "update usr_v developer", "password usr_v", "totp usr_v", "remove usr_v"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}

	// The audit log names the member by email, and keeps passwords out.
	var got []string
	for _, e := range cp.audits {
		got = append(got, e.Action+" "+e.Target)
		if d := string(e.Details); strings.Contains(d, "temporary-pass") {
			t.Errorf("a password is in the audit details of %s: %s", e.Action, d)
		}
	}
	wantAudit := []string{"member.add x@example.com", "member.update viewer@example.com", "member.update usr_owner", "member.password_reset viewer@example.com",
		"member.totp_reset viewer@example.com", "member.remove viewer@example.com", "member.remove usr_gone", "team.settings.set "}
	if !slices.Equal(got, wantAudit) {
		t.Errorf("audit %q, want %q", got, wantAudit)
	}
}
