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

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) SearchLogs(_ context.Context, project, env, name string, q controlplane.LogSearchQuery) (controlplane.LogSearch, error) {
	f.logSearch = q
	return controlplane.LogSearch{Entries: []controlplane.LogLine{{Time: time.Unix(1, 0).UTC(), Stream: "stdout", Server: "n1", Line: "found"}}}, nil
}

func (f *fakeControlPlane) LogCounts(_ context.Context, project, env, name string, q controlplane.LogSearchQuery) (controlplane.LogCounts, error) {
	f.logSearch = q
	return controlplane.LogCounts{Step: 60, Lines: []int64{3}, Warnings: []int64{0}, Errors: []int64{1}}, nil
}

func (f *fakeControlPlane) EnvironmentLogCounts(_ context.Context, project, env string, services []string, q controlplane.LogSearchQuery) (controlplane.LogCounts, error) {
	f.logSearch, f.logServices = q, services
	return controlplane.LogCounts{}, nil
}

func (f *fakeControlPlane) SearchEnvironmentLogs(_ context.Context, project, env string, services []string, q controlplane.LogSearchQuery) (controlplane.LogSearch, error) {
	f.logSearch, f.logServices = q, services
	return controlplane.LogSearch{Entries: []controlplane.LogLine{{Service: "web", Line: "found"}}}, nil
}

func (f *fakeControlPlane) EnvironmentLogs(_ context.Context, project, env string, q controlplane.EnvLogQuery) (controlplane.EnvLogs, error) {
	f.envLogs = q
	return controlplane.EnvLogs{Lines: []controlplane.EnvLogLine{{Service: "web", Line: "hello"}}}, nil
}

func (f *fakeControlPlane) EnvironmentMetrics(context.Context, string, string, string) (controlplane.EnvMetrics, error) {
	return controlplane.EnvMetrics{Range: "1h", Step: 60, Services: []controlplane.ServiceSeries{{Service: "web"}}}, nil
}

func (f *fakeControlPlane) ServiceTraffic(_ context.Context, project, env, name, rng string) (controlplane.Traffic, error) {
	return controlplane.Traffic{Range: rng, Total: controlplane.Requests{Requests: 7}}, nil
}

func (f *fakeControlPlane) ServiceTrafficPages(_ context.Context, project, env, name, rng string) (controlplane.TrafficPages, error) {
	return controlplane.TrafficPages{Range: rng, Pages: []controlplane.TrafficPage{{Method: "GET", Path: "/" + name}}}, nil
}

func (f *fakeControlPlane) EnvironmentTraffic(_ context.Context, project, env, rng string) (controlplane.EnvTraffic, error) {
	return controlplane.EnvTraffic{Range: rng, Services: []controlplane.ServiceRequests{{Service: project + "/" + env}}}, nil
}

func (f *fakeControlPlane) EnvironmentLinks(_ context.Context, project, env, rng string) (controlplane.EnvLinks, error) {
	return controlplane.EnvLinks{Range: rng, Links: []controlplane.Link{{From: project, To: env}}}, nil
}

func TestTraffic(t *testing.T) {
	for path, want := range map[string]string{
		"/api/v1/projects/shop/traffic/between?environment=dev&range=24h": `"from":"shop","to":"dev"`,
		"/api/v1/projects/shop/services/web/traffic?range=24h":            `"requests":7`,
		"/api/v1/projects/shop/services/web/traffic/pages?range=24h":      `"path":"/web"`,
		"/api/v1/projects/shop/traffic?range=24h&environment=production":  `"service":"shop/production"`,
	} {
		w := serve(t, &fakeControlPlane{}, "GET", path, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) || !strings.Contains(w.Body.String(), `"range":"24h"`) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestEnvironmentLogs(t *testing.T) {
	f := &fakeControlPlane{}
	w := serve(t, f, "GET", "/api/v1/projects/shop/logs?lines=50&q=boom&service=web&service=api&after=web%402026-12-22T10%3A00%3A00.5Z", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"service":"web","line":"hello"`) {
		t.Fatal(w.Code, w.Body)
	}
	if q := f.envLogs; q.Lines != 50 || q.Search != "boom" || !slices.Equal(q.Services, []string{"web", "api"}) || q.After["web"] != "2026-12-22T10:00:00.5Z" {
		t.Errorf("query = %+v", q)
	}
	if w := serve(t, f, "GET", "/api/v1/projects/shop/logs?lines=many", ""); w.Code != http.StatusBadRequest {
		t.Errorf("bad lines: %d", w.Code)
	}
	w = serve(t, f, "GET", "/api/v1/projects/shop/logs/search?source=http&service=web&field=status%3E%3D500", "")
	if w.Code != http.StatusOK || f.logSearch.Source != "http" || len(f.logSearch.Fields) != 1 || !slices.Equal(f.logServices, []string{"web"}) {
		t.Errorf("search: %d %+v %v", w.Code, f.logSearch, f.logServices)
	}
	w = serve(t, f, "GET", "/api/v1/projects/shop/logs/counts?service=api&level=error", "")
	if w.Code != http.StatusOK || f.logSearch.Level != "error" || !slices.Equal(f.logServices, []string{"api"}) {
		t.Errorf("counts: %d %+v %v", w.Code, f.logSearch, f.logServices)
	}
	if w := serve(t, f, "GET", "/api/v1/projects/shop/services/web/logs/counts?q=boom", ""); w.Code != http.StatusOK || f.logSearch.Search != "boom" || !strings.Contains(w.Body.String(), `"errors":[1]`) {
		t.Errorf("counts of a service: %d %s", w.Code, w.Body)
	}
	if w := serve(t, f, "GET", "/api/v1/projects/shop/metrics?range=1h", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"service":"web"`) {
		t.Errorf("metrics: %d %s", w.Code, w.Body)
	}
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
