package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/logstore"
	"github.com/Disdemon/Slipway/internal/state"
)

func (f *fakeControlPlane) SearchLogs(_ context.Context, project, env, name string, q controlplane.LogSearchQuery) (controlplane.LogSearch, error) {
	f.logSearch = q
	return controlplane.LogSearch{Entries: []controlplane.LogLine{{Time: time.Unix(1, 0).UTC(), Stream: "stdout", Server: "n1", Line: "found"}}}, nil
}

func (f *fakeControlPlane) LogSettings(context.Context) (controlplane.LogSettingsView, error) {
	return controlplane.LogSettingsView{LogSettings: state.DefaultLogSettings(), Servers: []controlplane.ServerLogs{}}, nil
}

func (f *fakeControlPlane) SetLogSettings(_ context.Context, l state.LogSettings) (controlplane.LogSettingsView, error) {
	f.logSettings = l
	return controlplane.LogSettingsView{LogSettings: l, Servers: []controlplane.ServerLogs{}}, nil
}

func (f *fakeControlPlane) LogDrains(context.Context) ([]controlplane.DrainView, error) {
	return []controlplane.DrainView{}, nil
}

func (f *fakeControlPlane) AddLogDrain(_ context.Context, req controlplane.DrainRequest) (controlplane.DrainView, error) {
	f.drainAdded = req
	return controlplane.DrainView{ID: "drain_1"}, nil
}

func (f *fakeControlPlane) DeleteLogDrain(context.Context, string) error { return nil }

func (f *fakeControlPlane) TestLogDrain(context.Context, string) ([]controlplane.DrainTest, error) {
	return []controlplane.DrainTest{{Server: "n1"}}, nil
}

func TestSearchLogsReadsTheQuery(t *testing.T) {
	f := &fakeControlPlane{}
	path := "/api/v1/projects/shop/services/web/logs/search?"
	w := serve(t, f, "GET", path+"q=boom&since=2026-12-11T10:00:00Z&source=all&limit=50&field=level%3Derror&field=status%3E%3D500", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"line":"found"`) {
		t.Fatal(w.Code, w.Body)
	}
	want := []logstore.Filter{{Field: "level", Op: "=", Value: "error"}, {Field: "status", Op: ">=", Value: "500"}}
	q := f.logSearch
	if q.Search != "boom" || q.Source != "" || q.Limit != 50 || q.Since.IsZero() || !q.Until.IsZero() || !slices.Equal(q.Fields, want) {
		t.Errorf("query = %+v", q)
	}
	for _, bad := range []string{"field=level", "since=yesterday", "limit=0", "field=status%3Eabc"} {
		if w := serve(t, f, "GET", path+bad, ""); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body)
		}
	}
}

func TestLogSearchesAreRateLimited(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: newFakeAuth(), Log: slog.New(slog.DiscardHandler)})
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/projects/shop/services/web/logs/search", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		h.ServeHTTP(w, req)
		return w
	}
	for range searchBurst {
		if w := get(); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body)
		}
	}
	if w := get(); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("after %d searches: %d %s", searchBurst, w.Code, w.Body)
	}
}

func TestAddingALogDrainKeepsItsSecretsOutOfTheAuditLog(t *testing.T) {
	f := &fakeControlPlane{}
	w := serve(t, f, "POST", "/api/v1/log-drains",
		`{"url":"https://logs.example.com/in?key=hush","headers":{"Authorization":"Bearer hush"}}`)
	if w.Code != http.StatusCreated || f.drainAdded.Headers["Authorization"] != "Bearer hush" {
		t.Fatal(w.Code, w.Body, f.drainAdded)
	}
	f.auditMu.Lock()
	defer f.auditMu.Unlock()
	if len(f.audits) != 1 || f.audits[0].Action != "log.drain.add" {
		t.Fatalf("audits = %+v", f.audits)
	}
	if raw := fmt.Sprintf("%v", f.audits[0].Details); strings.Contains(raw, "hush") {
		t.Errorf("the audit log holds the drain's secret: %s", raw)
	}
}
