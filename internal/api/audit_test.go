package api

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

func TestEveryWriteIsAudited(t *testing.T) {
	var src []byte
	for _, f := range []string{"server.go", "uptime.go", "aitools.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src = append(src, b...)
	}
	routes := regexp.MustCompile(`mux\.HandleFunc\("((?:GET|POST|PUT|DELETE|PATCH) /api/[^"]*)"`).FindAllStringSubmatch(string(src), -1)
	seen := map[string]bool{}
	// Probes report results every 15 seconds with their own token: that is
	// not a change anyone makes. Beginning a passkey step only hands out a
	// challenge; finishing it is audited. Looking at
	// who asks to sign in is no answer yet. Reading one's own inbox, or
	// choosing a theme, changes nothing for anyone else, and neither does
	// trying one's own device.
	notAudited := map[string]bool{"POST /api/v1/uptime/probe": true, "POST /api/v1/auth/passkey/begin": true,
		"POST /api/v1/passkeys/begin": true, "POST /api/v1/inbox/read": true, "POST /api/v1/auth/connect/check": true, "PATCH /api/v1/prefs": true,
		"POST /api/v1/devices/{id}/test": true}
	for _, m := range routes {
		seen[m[1]] = true
		if !strings.HasPrefix(m[1], "GET ") && !notAudited[m[1]] {
			if _, ok := auditActions[m[1]]; !ok {
				t.Errorf("%s changes something but has no audit action", m[1])
			}
		}
	}
	for route := range auditActions {
		if !seen[route] {
			t.Errorf("audit action for %s, which is not a route", route)
		}
	}
}

func TestAuditRecordsRequests(t *testing.T) {
	cp := &fakeControlPlane{}
	last := func() state.AuditEntry {
		t.Helper()
		if len(cp.audits) == 0 {
			t.Fatal("nothing was recorded")
		}
		return cp.audits[len(cp.audits)-1]
	}

	// A template says which of its inputs are secret, not their names.
	serve(t, cp, http.MethodPost, "/api/v1/projects/shop/templates/app", `{"inputs":{"database_dsn":"postgres://u:hunter2@h/d"}}`)
	serve(t, cp, http.MethodPost, "/api/v1/projects/shop/stacks/app/update", `{"revision":"r1","inputs":{"smtp_login":"hunter2"}}`)
	for i, want := range []string{`"database_dsn":"[redacted]"`, `"smtp_login":"[redacted]"`} {
		if e := cp.audits[i]; !strings.Contains(string(e.Details), want) {
			t.Errorf("%s: details %s lack %s", e.Action, e.Details, want)
		}
	}

	// A change, by an API token: secret values are left out, their names kept.
	rec := serve(t, cp, http.MethodPut, "/api/v1/projects/shop/services/web/env?environment=staging",
		`{"env":{"MODE":"prod"},"secrets":{"DB_PASSWORD":"hunter2","API_KEY":"sk-123"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("set env: %d %s", rec.Code, rec.Body)
	}
	e := last()
	if e.Action != "service.env.set" || e.ActorKind != state.ActorToken || e.Actor != owner.Email || e.ActorID != owner.ID ||
		e.Token != "cli" || e.Project != "shop" || e.Environment != "staging" || e.Target != "web" || e.Status != http.StatusOK ||
		e.Address == "" {
		t.Errorf("entry %+v", e)
	}
	details := string(e.Details)
	for _, want := range []string{`"MODE":"prod"`, `"DB_PASSWORD":"[redacted]"`, `"API_KEY":"[redacted]"`} {
		if !strings.Contains(details, want) {
			t.Errorf("details %s lack %s", details, want)
		}
	}
	if strings.Contains(details, "hunter2") || strings.Contains(details, "sk-123") {
		t.Errorf("a secret is in the details: %s", details)
	}

	// Settings with secrets in them.
	n := len(cp.audits)
	serve(t, cp, http.MethodPut, "/api/v1/smtp", `{"host":"smtp.example.com","username":"apikey","password":"s3cret","from":"a@example.com"}`)
	serve(t, cp, http.MethodPut, "/api/v1/ai", `{"api_key":"sk-ant-xyz","model":"claude-opus-5-5"}`)
	serve(t, cp, http.MethodPut, "/api/v1/backup-storage", `{"endpoint":"https://s3.example.com","bucket":"b","access_key":"AKIA","secret_key":"S3secret"}`)
	serve(t, cp, http.MethodPost, "/api/v1/alert-channels", `{"kind":"discord","name":"ops","url":"https://discord.com/api/webhooks/1/TOKEN"}`)
	serve(t, cp, http.MethodPut, "/api/v1/projects/shop/services/api", `{"git":{"repository":"https://github.com/a/b"},"git_token":"ghp_secret"}`)
	if len(cp.audits) != n+5 {
		t.Fatalf("recorded %d of 5", len(cp.audits)-n)
	}
	for _, e := range cp.audits[n:] {
		for _, secret := range []string{"s3cret", "sk-ant-xyz", "S3secret", "TOKEN", "ghp_secret"} {
			if strings.Contains(string(e.Details), secret) {
				t.Errorf("%s: %s is in %s", e.Action, secret, e.Details)
			}
		}
	}

	// A project's own creation is in its activity.
	serve(t, cp, http.MethodPost, "/api/v1/projects", `{"name":"blog"}`)
	if e := last(); e.Action != "project.create" || e.Project != "blog" {
		t.Errorf("create project: %+v", e)
	}
	serve(t, cp, http.MethodPost, "/api/v1/projects/shop/environments", `{"name":"qa","from":"production"}`)
	if e := last(); e.Action != "environment.create" || e.Project != "shop" || e.Environment != "qa" {
		t.Errorf("create environment: %+v", e)
	}
	serve(t, cp, http.MethodPost, "/api/v1/projects/shop/eject", `{"environment":"staging","with_secrets":true}`)
	if e := last(); e.Environment != "staging" || !strings.Contains(string(e.Details), `"with_secrets":true`) {
		t.Errorf("eject: %+v %s", e, e.Details)
	}

	// Reads are not recorded, except those that reveal secrets.
	n = len(cp.audits)
	serve(t, cp, http.MethodGet, "/api/v1/projects", "")
	if len(cp.audits) != n {
		t.Errorf("a read was recorded: %+v", last())
	}
	serve(t, cp, http.MethodGet, "/api/v1/projects/shop/services/web/webhook", "")
	if e := last(); e.Action != "service.webhook.view" || e.Target != "web" {
		t.Errorf("webhook read: %+v", e)
	}

	// Sign-ins, failed and not, name the account.
	h := NewHandler(cp, Options{Auth: newFakeAuth()})
	browser(t, h, http.MethodPost, "/api/v1/auth/login", `{"email":"me@example.com","password":"wrong"}`, "", true)
	e = last()
	if e.Action != "auth.login" || e.ActorKind != state.ActorAnonymous || e.Actor != owner.Email || e.Status != http.StatusUnauthorized ||
		strings.Contains(string(e.Details), "wrong") {
		t.Errorf("failed sign-in: %+v %s", e, e.Details)
	}
	browser(t, h, http.MethodPost, "/api/v1/auth/login", `{"email":"me@example.com","password":"`+testPass+`"}`, "", true)
	if e := last(); e.ActorKind != state.ActorUser || e.Status != http.StatusOK || strings.Contains(string(e.Details), testPass) {
		t.Errorf("sign-in: %+v", e)
	}
	browser(t, h, http.MethodPost, "/api/v1/auth/logout", "", testCookie, true)
	if e := last(); e.Action != "auth.logout" || e.ActorKind != state.ActorUser || e.Actor != owner.Email {
		t.Errorf("sign-out: %+v", e)
	}

	// Refused changes are recorded with their status.
	serve(t, cp, http.MethodPut, "/api/v1/audit/settings", `{"retention_days":3}`)
	if e := last(); e.Action != "audit.retention.set" || e.Status != http.StatusBadRequest {
		t.Errorf("refused: %+v", e)
	}
}

func TestAuditRoutes(t *testing.T) {
	cp := &fakeControlPlane{auditDays: 365}
	for range 3 {
		serve(t, cp, http.MethodPost, "/api/v1/projects/shop/services/web/redeploy", "")
	}
	var page AuditPage
	rec := serve(t, cp, http.MethodGet, "/api/v1/audit?limit=2", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Entries) != 2 || page.Next != 2 {
		t.Fatalf("page %s, %v", rec.Body, err)
	}
	rec = serve(t, cp, http.MethodGet, "/api/v1/audit?limit=2&before=2", "")
	page = AuditPage{}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Entries) != 1 || page.Next != 0 {
		t.Fatalf("next page %s, %v", rec.Body, err)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/audit?since=yesterday", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bad since: %d", rec.Code)
	}
	rec = serve(t, cp, http.MethodGet, "/api/v1/audit/export?format=csv", "")
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	if rec.Code != http.StatusOK || len(lines) != 4 || !strings.HasPrefix(lines[0], "seq,at,actor_kind") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), ".csv") {
		t.Fatalf("csv export %d: %s", rec.Code, rec.Body)
	}
	// The export itself was recorded, after it was written.
	if e := cp.audits[len(cp.audits)-1]; e.Action != "audit.export" {
		t.Errorf("export not recorded: %+v", e)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/audit/verify", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("verify %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/audit/settings", `{"retention_days":90}`); rec.Code != http.StatusOK || cp.auditDays != 90 {
		t.Errorf("set retention %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/audit/settings", ""); !strings.Contains(rec.Body.String(), `"retention_days":90`) {
		t.Errorf("retention %s", rec.Body)
	}
}
