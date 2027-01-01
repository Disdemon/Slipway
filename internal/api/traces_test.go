package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

func (f *fakeControlPlane) Traces(_ context.Context, project, env string, q controlplane.TraceQuery) (controlplane.TraceList, error) {
	f.traces = q
	return controlplane.TraceList{Requests: []controlplane.TraceSummary{{ID: "x", Name: "GET /"}}}, nil
}

func (f *fakeControlPlane) Trace(_ context.Context, project, env, id string, at time.Time) (controlplane.Trace, error) {
	f.traces = controlplane.TraceQuery{Search: id, Since: at}
	return controlplane.Trace{}, nil
}

func TestTracesReadTheQuery(t *testing.T) {
	f := &fakeControlPlane{}
	w := serve(t, f, "GET", "/api/v1/projects/shop/traces?service=web&q=orders&failed=true&min_ms=500&sort=slowest&limit=20&since=2026-12-31T10:00:00Z", "")
	q := f.traces
	if w.Code != http.StatusOK || len(q.Services) != 1 || q.Search != "orders" || !q.Failed || q.MinMillis != 500 || !q.Slowest || q.Limit != 20 || q.Since.Hour() != 10 {
		t.Errorf("%d %+v", w.Code, q)
	}
	for _, bad := range []string{"sort=best", "min_ms=-1", "limit=x", "since=yesterday"} {
		if w := serve(t, f, "GET", "/api/v1/projects/shop/traces?"+bad, ""); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	w = serve(t, f, "GET", "/api/v1/projects/shop/traces/0af7651916cd43dd8448eb211c80319c?at=2026-12-31T10:00:00Z", "")
	if w.Code != http.StatusOK || f.traces.Search != "0af7651916cd43dd8448eb211c80319c" || f.traces.Since.Hour() != 10 {
		t.Errorf("one: %d %+v", w.Code, f.traces)
	}
}
