package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

// A form that was open while somebody else changed the same thing sends only
// what it changed: the rest must stay as it is.

func TestChangeEnvNamesOnlyWhatChanges(t *testing.T) {
	for _, path := range []string{"/api/v1/projects/shop/services/web/env", "/api/v1/projects/shop/shared"} {
		f := &fakeControlPlane{}
		rec := serve(t, f, http.MethodPut, path, `{"change_env":{"A":"1","OLD":null}}`)
		if rec.Code != http.StatusOK || f.setEnv != nil || len(f.changeEnv) != 2 || *f.changeEnv["A"] != "1" || f.changeEnv["OLD"] != nil {
			t.Errorf("%s: %d %s %v %v", path, rec.Code, rec.Body, f.setEnv, f.changeEnv)
		}
		if rec := serve(t, f, http.MethodPut, path, `{"env":{},"change_env":{"A":"1"}}`); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: both = %d", path, rec.Code)
		}
	}
}

func TestPutServiceNewOnly(t *testing.T) {
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodPut, "/api/v1/projects/default/services/web", `{"image":"nginx","new":true}`); rec.Code != http.StatusOK || !f.newOnly {
		t.Fatalf("new: %d %s, %v", rec.Code, rec.Body, f.newOnly)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/projects/default/services/web", `{"image":"nginx"}`); rec.Code != http.StatusOK || f.newOnly {
		t.Fatalf("without it: %d, %v", rec.Code, f.newOnly)
	}
}

func TestBackupScheduleRoute(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPatch, "/api/v1/projects/shop/services/db/backup-schedule", `{"schedule":"daily"}`)
	if rec.Code != http.StatusOK || f.schedule == nil || *f.schedule.Schedule != "daily" || f.schedule.Keep != nil || f.schedule.Stop != nil {
		t.Fatalf("%d %s %+v", rec.Code, rec.Body, f.schedule)
	}
}

func TestPatchKeepsWhatIsLeftOut(t *testing.T) {
	f := &fakeControlPlane{projects: []state.Project{{Name: "shop", Previews: &state.PreviewSettings{Domain: "p.example.com", TTLSeconds: 3600, Max: 4,
		Base: "staging", Env: map[string]string{"A": "1"}, SleepAfter: 30}}, {Name: "plain"}}}
	patch := func(path, body string) {
		t.Helper()
		if rec := serve(t, f, http.MethodPatch, path, body); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	want := func(got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("saved %+v, want %+v", got, want)
		}
	}

	patch("/api/v1/log-settings", `{"http_logs":false}`)
	logs := state.DefaultLogSettings()
	logs.HTTPLogs = false
	want(f.logSettings, logs)

	patch("/api/v1/status-pages/1", `{"title":"Acme"}`)
	page := fakePage()
	page.Title = "Acme"
	want(f.savedPage, page)
	patch("/api/v1/status-pages/1", `{"groups":[]}`)
	want(len(f.savedPage.Groups), 0)
	if rec := serve(t, f, http.MethodPatch, "/api/v1/status-pages/9", `{"title":"Acme"}`); rec.Code != http.StatusNotFound {
		t.Errorf("no such page: %d", rec.Code)
	}

	previews := *f.projects[0].Previews
	previews.Max = 9
	patch("/api/v1/projects/shop/previews", `{"max":9}`)
	want(*f.previewSettings, previews)
	previews.Max, previews.Env = 4, map[string]string{"B": "2"}
	patch("/api/v1/projects/shop/previews", `{"env":{"B":"2"}}`)
	want(*f.previewSettings, previews)
	if rec := serve(t, f, http.MethodPatch, "/api/v1/projects/plain/previews", `{"max":9}`); rec.Code != http.StatusConflict {
		t.Errorf("previews that are off: %d", rec.Code)
	}

	patch("/api/v1/projects/default/services/web/drill", `{"check":"SELECT 1"}`)
	want(*f.drill, state.DrillSettings{Schedule: state.DrillDaily, At: state.DefaultDrillAt, Check: "SELECT 1"})
}

func TestPatchMembersAndProviders(t *testing.T) {
	f := teamAuth()
	f.saved = []state.SSOProvider{{ID: "google", ClientID: "c", JoinDomains: []string{"example.com"}, JoinRole: "viewer"}}
	h := NewHandler(&fakeControlPlane{}, Options{Auth: f})
	if rec := browser(t, h, "PATCH", "/api/v1/members/usr_s", `{"role":"viewer"}`, "c-admin", true); rec.Code != http.StatusOK ||
		!reflect.DeepEqual(f.updated, state.MemberUpdate{Role: "viewer", Projects: []string{"shop"}}) {
		t.Errorf("role: %d %s %+v", rec.Code, rec.Body, f.updated)
	}
	if rec := browser(t, h, "PATCH", "/api/v1/members/usr_d", `{"all_projects":false,"projects":["shop"]}`, "c-admin", true); rec.Code != http.StatusOK ||
		!reflect.DeepEqual(f.updated, state.MemberUpdate{Role: state.RoleDeveloper, Projects: []string{"shop"}}) {
		t.Errorf("projects: %d %s %+v", rec.Code, rec.Body, f.updated)
	}
	if rec := browser(t, h, "PATCH", "/api/v1/members/usr_x", `{"role":"viewer"}`, "c-admin", true); rec.Code != http.StatusNotFound {
		t.Errorf("no such member: %d", rec.Code)
	}
	if rec := browser(t, h, "PATCH", "/api/v1/members/usr_s", `{"role":"viewer"}`, "c-dev", true); rec.Code != http.StatusForbidden {
		t.Errorf("a developer: %d", rec.Code)
	}

	rec := browser(t, h, "PATCH", "/api/v1/sso/google", `{"join_role":"developer"}`, "c-admin", true)
	got := f.saved[len(f.saved)-1]
	if rec.Code != http.StatusOK || got.ClientID != "c" || got.ClientSecret != "" || len(got.JoinDomains) != 1 || got.JoinRole != "developer" {
		t.Errorf("provider: %d %s %+v", rec.Code, rec.Body, got)
	}
	if rec := browser(t, h, "PATCH", "/api/v1/sso/github", `{"client_id":"x"}`, "c-admin", true); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not set up") {
		t.Errorf("a provider that is not set up: %d %s", rec.Code, rec.Body)
	}
}
