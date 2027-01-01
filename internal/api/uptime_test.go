package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/uptime"
)

// The fake control plane's uptime: one check (#1, in default), one page
// (acme, at status.acme.test) and one probe token.

const fakeProbeToken = "slpp_good"

func (f *fakeControlPlane) ListUptimeChecks(context.Context) ([]controlplane.UptimeCheckView, error) {
	return []controlplane.UptimeCheckView{
		{UptimeCheck: state.UptimeCheck{ID: 1, Project: "default", Name: "api", Kind: "http", Target: "https://api.example.com/", Status: "up"}},
		{UptimeCheck: state.UptimeCheck{ID: 2, Project: "secret", Name: "hidden", Kind: "tcp", Target: "example.com:22"}},
	}, nil
}

func (f *fakeControlPlane) GetUptimeCheck(_ context.Context, project string, id int64) (controlplane.UptimeCheckView, error) {
	if project != "default" || id != 1 {
		return controlplane.UptimeCheckView{}, controlplane.ErrNotFound
	}
	return controlplane.UptimeCheckView{UptimeCheck: state.UptimeCheck{ID: 1, Project: "default"}}, nil
}

func (f *fakeControlPlane) CreateUptimeCheck(_ context.Context, project string, c state.UptimeCheck) (state.UptimeCheck, error) {
	f.uptimeCreated = c
	c.ID, c.Project = 3, project
	return c, nil
}

func (f *fakeControlPlane) UpdateUptimeCheck(_ context.Context, _ string, id int64, u state.UptimeCheckUpdate) (state.UptimeCheck, error) {
	f.uptimePatched = u
	return state.UptimeCheck{ID: id}, nil
}

func (f *fakeControlPlane) DeleteUptimeCheck(_ context.Context, _ string, id int64) error {
	if id != 1 {
		return controlplane.ErrNotFound
	}
	return nil
}

func (f *fakeControlPlane) ListProbes(context.Context) ([]state.Probe, error) { return nil, nil }

func (f *fakeControlPlane) CreateProbe(_ context.Context, name string) (controlplane.NewProbe, error) {
	return controlplane.NewProbe{Probe: state.Probe{ID: "probe_1", Name: name}, Token: fakeProbeToken}, nil
}

func (f *fakeControlPlane) DeleteProbe(context.Context, string) error { return nil }

func (f *fakeControlPlane) ProbeByToken(_ context.Context, token string) (state.Probe, error) {
	if token != fakeProbeToken {
		return state.Probe{}, controlplane.ErrUnauthenticated
	}
	return state.Probe{ID: "probe_1"}, nil
}

func (f *fakeControlPlane) ProbeExchange(_ context.Context, _ state.Probe, address string, results []uptime.Result) ([]uptime.Check, error) {
	f.probeResults, f.probeAddress = results, address
	return []uptime.Check{{ID: 1, Kind: "http", Target: "https://api.example.com/", Interval: 60, Timeout: 10}}, nil
}

func (f *fakeControlPlane) ListStatusPages(context.Context) ([]state.StatusPage, error) {
	return []state.StatusPage{fakePage()}, nil
}

func fakePage() state.StatusPage {
	return state.StatusPage{ID: 1, Slug: "acme", Title: "Acme <Corp>", Domain: "status.acme.test",
		Groups: []state.StatusGroup{{Name: "Core", Components: []state.StatusComponent{{CheckID: 1, Name: "Website"}}}}}
}

func (f *fakeControlPlane) SaveStatusPage(_ context.Context, p state.StatusPage) (state.StatusPage, error) {
	f.savedPage = p
	if p.ID == 0 {
		p.ID = 2
	}
	return p, nil
}

func (f *fakeControlPlane) DeleteStatusPage(context.Context, int64) error { return nil }

func (f *fakeControlPlane) StatusDomains(ctx context.Context) ([]string, error) {
	if f.statusDomains != nil {
		return f.statusDomains(ctx)
	}
	return []string{"status.acme.test"}, nil
}

func (f *fakeControlPlane) PublicStatusPage(_ context.Context, slug, domain string) (state.StatusPage, error) {
	if slug == "acme" || domain == "status.acme.test" {
		return fakePage(), nil
	}
	return state.StatusPage{}, controlplane.ErrNotFound
}

func (f *fakeControlPlane) StatusPageView(_ context.Context, p state.StatusPage) (controlplane.StatusView, error) {
	day := controlplane.StatusDay{Day: "2026-12-01", Uptime: 0.9, DownMinutes: 144}
	resolved := time.Date(2026, 12, 1, 12, 30, 0, 0, time.UTC)
	return controlplane.StatusView{Page: p, Overall: "degraded", UpdatedAt: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Groups: []controlplane.StatusGroupView{{Name: "Core", Components: []controlplane.StatusComponentView{
			{Name: "Website", Status: "down", Uptime: 0.9, Days: []controlplane.StatusDay{day, {Day: "2026-12-02", Uptime: -1}}}}}},
		Active: []state.Incident{},
		Past: []state.Incident{{ID: 4, Title: "Website is down", Status: "resolved", Impact: "major", StartedAt: resolved.Add(-time.Hour), ResolvedAt: &resolved,
			Updates: []state.IncidentUpdate{{Status: "resolved", Message: "It is working again.", CreatedAt: resolved}}}},
	}, nil
}

func (f *fakeControlPlane) OpenIncident(_ context.Context, pageID int64, r controlplane.IncidentRequest) (state.Incident, error) {
	f.incident = r
	return state.Incident{ID: 5, PageID: pageID, Title: r.Title}, nil
}

func (f *fakeControlPlane) UpdateIncident(_ context.Context, id int64, r controlplane.IncidentRequest) (state.Incident, error) {
	f.incident = r
	return state.Incident{ID: id}, nil
}

func (f *fakeControlPlane) ListIncidents(context.Context) ([]state.Incident, error) {
	return []state.Incident{{ID: 1, CheckID: 1, Title: "api is down"}, {ID: 2, CheckID: 2, Title: "hidden is down"}, {ID: 3, PageID: 1, Title: "Maintenance"}}, nil
}

func TestUptimeRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodGet, "/api/v1/uptime/checks", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"api"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/projects/default/uptime/checks", `{"kind":"keyword","target":"https://example.com/","keyword":"ok","interval_seconds":120}`)
	if rec.Code != http.StatusCreated || f.uptimeCreated.Keyword != "ok" || f.uptimeCreated.Interval != 120 {
		t.Fatalf("create: %d %s %+v", rec.Code, rec.Body, f.uptimeCreated)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/default/uptime/checks", `{"kind":"http","target":"x","bogus":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	rec = serve(t, f, http.MethodPatch, "/api/v1/projects/default/uptime/checks/1", `{"enabled":false}`)
	if rec.Code != http.StatusOK || f.uptimePatched.Enabled == nil || *f.uptimePatched.Enabled {
		t.Fatalf("patch: %d %+v", rec.Code, f.uptimePatched)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/default/uptime/checks/x", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("bad id: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/projects/default/uptime/checks/9", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing: %d", rec.Code)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/uptime/probes", `{"name":"fra-1"}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"token":"slpp_good"`) {
		t.Fatalf("create probe: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodPut, "/api/v1/status-pages/1", `{"slug":"acme","title":"Acme","groups":[{"name":"Core","components":[{"check_id":1}]}]}`)
	if rec.Code != http.StatusOK || f.savedPage.ID != 1 || len(f.savedPage.Groups) != 1 {
		t.Fatalf("save page: %d %s %+v", rec.Code, rec.Body, f.savedPage)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/status-pages/1/incidents", `{"title":"Slow","status":"identified","message":"We know."}`)
	if rec.Code != http.StatusCreated || f.incident.Title != "Slow" || f.incident.By == "" {
		t.Fatalf("open incident: %d %s %+v", rec.Code, rec.Body, f.incident)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/incidents/5/updates", `{"status":"resolved","message":"Fixed."}`)
	if rec.Code != http.StatusOK || f.incident.Status != "resolved" {
		t.Fatalf("update incident: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/incidents", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Maintenance") {
		t.Fatalf("incidents: %d %s", rec.Code, rec.Body)
	}
}

func TestProbeExchange(t *testing.T) {
	f := &fakeControlPlane{}
	h := NewHandler(f, Options{Auth: newFakeAuth(), Log: slog.New(slog.DiscardHandler)})
	exchange := func(token, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/uptime/probe", strings.NewReader(body))
		req.RemoteAddr = "203.0.113.7:4000"
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := exchange("", `{"results":[]}`); rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := exchange("slpp_bad", `{"results":[]}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", rec.Code)
	}
	// A dashboard token is not a probe token.
	if rec := exchange(testToken, `{"results":[]}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("API token: %d", rec.Code)
	}
	rec := exchange(fakeProbeToken, `{"results":[{"check_id":1,"time":"2026-12-01T00:00:00Z","ok":false,"latency_ms":12,"error":"timed out"}]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"target":"https://api.example.com/"`) {
		t.Fatalf("exchange: %d %s", rec.Code, rec.Body)
	}
	if len(f.probeResults) != 1 || f.probeResults[0].Error != "timed out" || f.probeAddress != "203.0.113.7" {
		t.Fatalf("results: %+v from %s", f.probeResults, f.probeAddress)
	}

	// No more at once than a probe keeps, and no fields slipd does not know.
	many := func(n int) string {
		return `{"results":[` + strings.TrimSuffix(strings.Repeat("{},", n), ",") + `]}`
	}
	if rec := exchange(fakeProbeToken, many(uptime.MaxPending)); rec.Code != http.StatusOK || len(f.probeResults) != uptime.MaxPending {
		t.Errorf("as many as it keeps: %d, %d results", rec.Code, len(f.probeResults))
	}
	for _, body := range []string{many(uptime.MaxPending + 1), `{"results":[{"bogus":1}]}`, `{"results":{}}`, `{"results":[{}`} {
		if rec := exchange(fakeProbeToken, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%.40s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := exchange(fakeProbeToken, `{"results":null}`); rec.Code != http.StatusOK || len(f.probeResults) != 0 {
		t.Errorf("none: %d %s", rec.Code, rec.Body)
	}

	// What comes without a probe's token is not read.
	body := strings.NewReader(many(500_000))
	size := body.Len()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/uptime/probe", body))
	if rec.Code != http.StatusUnauthorized || body.Len() != size {
		t.Errorf("a stranger: %d, and %d bytes were read", rec.Code, size-body.Len())
	}
}

// A database that does not answer holds the dashboard up for a moment, not
// each of its requests in turn.
func TestStatusDomainsWithoutTheDatabase(t *testing.T) {
	defer func(d time.Duration) { statusAsk = d }(statusAsk)
	statusAsk = 100 * time.Millisecond
	var asked atomic.Int32
	hangs := func(ctx context.Context) ([]string, error) {
		asked.Add(1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return nil, errors.New("the database is away")
		}
	}
	cp := &fakeControlPlane{statusDomains: hangs}
	var d statusDomains
	is := func(want bool) {
		t.Helper()
		if got := d.has(t.Context(), cp, "status.acme.test"); got != want {
			t.Errorf("a status page's domain: %v, want %v", got, want)
		}
	}
	is(false)
	cp.statusDomains = nil
	is(true) // not remembered as none

	cp.statusDomains = hangs
	asked.Store(0)
	d.at = d.at.Add(-time.Minute)
	start := time.Now()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { is(true) })
	}
	wg.Wait()
	is(true)
	if took := time.Since(start); took > time.Second || asked.Load() != 1 {
		t.Errorf("21 requests took %s and asked %d times", took, asked.Load())
	}
}

func TestStatusPagePublic(t *testing.T) {
	f := &fakeControlPlane{}
	h := NewHandler(f, Options{Auth: newFakeAuth(), Log: slog.New(slog.DiscardHandler),
		UI: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "dashboard") })})
	get := func(host, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = host
		h.ServeHTTP(rec, req)
		return rec
	}
	// No sign-in is needed, on the dashboard's address or the page's own.
	for _, c := range []struct{ host, path string }{{"slipway.example.com", "/status/acme"}, {"status.acme.test", "/"}, {"STATUS.ACME.TEST:443", "/"}} {
		rec := get(c.host, c.path)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, "Acme &lt;Corp&gt;") || !strings.Contains(body, "Some systems are having problems") ||
			!strings.Contains(body, `class="partial"`) && !strings.Contains(body, `class="down"`) || !strings.Contains(body, "Website is down") {
			t.Fatalf("%s%s: %d %s", c.host, c.path, rec.Code, body)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
			t.Fatalf("CSP: %q", csp)
		}
	}
	if rec := get("status.acme.test", "/status.json"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"overall":"degraded"`) {
		t.Fatalf("json: %d %s", rec.Code, rec.Body)
	}
	// A page's domain reaches nothing else.
	for _, p := range []string{"/api/v1/projects", "/settings", "/status/acme"} {
		if rec := get("status.acme.test", p); rec.Code != http.StatusNotFound {
			t.Fatalf("%s on the page's domain: %d", p, rec.Code)
		}
	}
	if rec := get("slipway.example.com", "/status/nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing page: %d", rec.Code)
	}
	if rec := get("slipway.example.com", "/settings"); rec.Body.String() != "dashboard" {
		t.Fatalf("dashboard: %s", rec.Body)
	}
}
