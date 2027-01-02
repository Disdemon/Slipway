package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestData(t *testing.T) {
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: teamAuth(), Log: slog.New(slog.DiscardHandler)})
	call := func(cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/projects/shop/services/db/"+strings.TrimPrefix("data/"+path, "data//"), strings.NewReader(body))
		req.Header.Set("Cookie", SessionCookie+"="+cookie)
		req.Header.Set("X-Dokforge-Request", "1")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// A Viewer sees no data.
	for _, c := range [][2]string{{"GET", "tables"}, {"POST", "rows"}, {"POST", "query"}, {"POST", "change"}} {
		if rec := call("c-viewer", c[0], c[1], `{}`); rec.Code != http.StatusForbidden {
			t.Errorf("a viewer, %s: %d", c[1], rec.Code)
		}
	}
	if rec := call("c-dev", "GET", "tables", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"pets"`) {
		t.Errorf("tables: %d %s", rec.Code, rec.Body)
	}
	if rec := call("c-viewer", "GET", "health", ""); rec.Code != http.StatusForbidden {
		t.Errorf("a viewer sees queries: %d", rec.Code)
	}
	if rec := call("c-dev", "GET", "health", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"version":"17.2"`) {
		t.Errorf("health: %d %s", rec.Code, rec.Body)
	}
	if rec := call("c-dev", "PUT", "/query-stats", `{"on":true}`); rec.Code != http.StatusOK || cp.queryStats == nil || !*cp.queryStats {
		t.Errorf("counting: %d %s", rec.Code, rec.Body)
	}
	// What is refused, or not understood, is not in the log either.
	for _, c := range []struct {
		cookie, method, path, body string
		want                       int
	}{
		{"c-viewer", "POST", "change", `{"table":"pets","action":"update","values":{"name":"Private Name"}}`, 403},
		{"c-viewer", "POST", "query", `{"sql":"SELECT 'Private Name'"}`, 403},
		{"c-dev", "POST", "query", `{"sql":"ALTER USER ann PASSWORD 'hunter2'","writes":true}`, 400},
		{"c-dev", "POST", "rows", `{"table":"pets","column":"name","op":"eq","value":"ann@example.com","limit":5}`, 400},
		{"c-viewer", "PUT", "/files/content", `{"path":"/data/a","text":"Private Name"}`, 403},
		{"c-viewer", "POST", "/files/upload?path=/data/a", `{"name":"Private Name"}`, 403},
	} {
		if rec := call(c.cookie, c.method, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
		if e := cp.audits[len(cp.audits)-1]; e.Status != c.want || string(e.Details) != fmt.Sprintf(`{"request":{"bytes":%d}}`, len(c.body)) {
			t.Errorf("%s %s: the log has %d %s", c.method, c.path, e.Status, e.Details)
		}
	}
	rec := call("c-dev", "POST", "rows?environment=staging", `{"table":"pets","column":"name","op":"eq","value":"ann@example.com","sort":"id"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rows":[[null]]`) {
		t.Errorf("rows: %d %s", rec.Code, rec.Body)
	}
	if f := cp.dataPage.Filter; f == nil || f.Value != "ann@example.com" || cp.dataPage.Sort != "id" {
		t.Errorf("asked for %+v", cp.dataPage)
	}
	if rec := call("c-dev", "POST", "query", `{"sql":"UPDATE users SET password = 'hunter2'","write":true}`); rec.Code != http.StatusOK || !cp.dataWrite {
		t.Errorf("query: %d %s", rec.Code, rec.Body)
	}
	if rec := call("c-dev", "POST", "change", `{"table":"pets","action":"update","key":{"id":"7"},"values":{"name":"Private Name","born":null}}`); rec.Code != http.StatusNoContent {
		t.Errorf("change: %d %s", rec.Code, rec.Body)
	}
	if v, ok := cp.dataChange.Values["born"]; !ok || v != nil {
		t.Errorf("a null is lost: %+v", cp.dataChange)
	}
	// The log says who did what to which row, not what is in it.
	var log strings.Builder
	actions := map[string]bool{}
	for _, e := range cp.audits {
		if e.Status < 300 {
			actions[e.Action] = true
		}
		log.Write(e.Details)
	}
	if !actions["database.query_stats"] || !actions["service.data.view"] || !actions["service.data.query"] || !actions["service.data.change"] {
		t.Errorf("audited %v", actions)
	}
	for _, secret := range []string{"ann@example.com", "hunter2", "Private Name"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("the audit log holds %q: %s", secret, log.String())
		}
	}
	for _, want := range []string{`"id":"7"`, `"columns":["born","name"]`, "UPDATE users", `"filtered_by":"name"`} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the audit log does not say %s: %s", want, log.String())
		}
	}
}
