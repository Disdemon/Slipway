package controlplane

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/templates"
)

const kumaTemplate = `title = "Kuma"
description = "Monitoring."
category = "Monitoring"
website = "https://uptime.kuma.pet"

[check]
path = "/"
`

const kumaStack = `[services.kuma]
image = "louislam/uptime-kuma:2.5.13"
domains = ["{{domain}}:3001"]
volumes = ["kuma-data:/app/data"]
`

// A catalogue server: it serves index.json with an ETag, answers 304 when
// it has not changed, and can be told to fail.
type catalogueServer struct {
	mu     sync.Mutex
	body   []byte
	status int
	// busy answers that many requests with a 503 first.
	busy int
	auth []string
	hits int
	// checks is its checks.json, and checksAuth what came with a request
	// for it.
	checks     []byte
	checksAuth string
}

func (c *catalogueServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.URL.Path == "/checks.json" {
		c.checksAuth += r.Header.Get("Authorization")
		if c.checks == nil {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = w.Write(c.checks)
		return
	}
	c.hits++
	c.auth = append(c.auth, r.Header.Get("Authorization"))
	if c.busy > 0 {
		c.busy--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if c.status != 0 {
		w.WriteHeader(c.status)
		return
	}
	etag := fmt.Sprintf(`"%x"`, sha256.Sum256(c.body))
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	_, _ = w.Write(c.body)
}

func TestTemplateCatalogues(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	store := statetest.Open(t)
	cp, err := New(Config{DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443",
		Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }}, store)
	if err != nil {
		t.Fatal(err)
	}
	index, err := templates.BuildIndex(fstest.MapFS{
		"kuma/template.toml": {Data: []byte(kumaTemplate)},
		"kuma/dokforge.toml": {Data: []byte(kumaStack)},
	}, "Acme", "checks.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := &catalogueServer{body: index}
	ts := httptest.NewTLSServer(srv)
	defer ts.Close()
	cp.catalogueHTTP = ts.Client()

	// DokForge's own catalogue is there from the start, not yet fetched.
	list, err := cp.TemplateCatalogues(ctx)
	if err != nil || len(list) != 2 || list[1].ID != state.DefaultCatalogue || !list[0].Tested() || !list[1].Builtin || !list[1].Enabled || list[1].Templates != 0 {
		t.Fatalf("catalogues %+v, %v", list, err)
	}
	if err := cp.DeleteTemplateCatalogue(ctx, state.DefaultCatalogue); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("remove DokForge's: %v", err)
	}
	other := "https://example.com/index.json"
	if _, err := cp.UpdateTemplateCatalogue(ctx, state.DefaultCatalogue, state.CatalogueUpdate{URL: &other}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("retarget DokForge's: %v", err)
	}
	off := false
	for _, id := range []string{state.DefaultCatalogue, state.TestedCatalogue} {
		if _, err := cp.UpdateTemplateCatalogue(ctx, id, state.CatalogueUpdate{Enabled: &off}); err != nil {
			t.Fatal(err)
		}
	}

	for _, bad := range []state.TemplateCatalogue{
		{ID: "acme", Title: "Acme", URL: "http://example.com/index.json"},
		{ID: "acme", Title: "Acme", URL: "https://user:pw@example.com/index.json"},
		{ID: "Acme!", Title: "Acme", URL: ts.URL},
		{ID: "acme", URL: ts.URL},
	} {
		if _, err := cp.AddTemplateCatalogue(ctx, bad); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("add %+v: %v", bad, err)
		}
	}
	// Adding one fetches it, with its token.
	v, err := cp.AddTemplateCatalogue(ctx, state.TemplateCatalogue{ID: "acme", Title: "Acme", URL: ts.URL + "/index.json", Token: "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Templates != 1 || v.Error != "" || v.FetchedAt == nil || !v.TokenSet || srv.auth[0] != "Bearer s3cret" {
		t.Fatalf("added %+v, auth %v", v, srv.auth)
	}
	if _, err := cp.AddTemplateCatalogue(ctx, state.TemplateCatalogue{ID: "acme", Title: "Acme", URL: ts.URL}); !errors.Is(err, ErrConflict) {
		t.Fatalf("add twice: %v", err)
	}
	elsewhere := "https://evil.example/index.json"
	if _, err := cp.UpdateTemplateCatalogue(ctx, "acme", state.CatalogueUpdate{URL: &elsewhere}); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "token again") {
		t.Fatalf("its token went to another server: %v", err)
	}
	all, err := cp.Templates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	last := all[len(all)-1]
	if len(all) != 21 || last.Name != "kuma" || last.Tier != templates.TierCommunity || last.Catalogue != "acme" || all[0].Tier != templates.TierVerified {
		t.Fatalf("%d templates, last %+v", len(all), last)
	}
	if _, err := cp.Template(ctx, "kuma", "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.Template(ctx, "kuma", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("kuma as a verified template: %v", err)
	}

	// Its checks mark a template, as long as they are of the same files.
	if last.Tried != nil || last.Digest == "" {
		t.Fatalf("tried %+v, digest %q", last.Tried, last.Digest)
	}
	setChecks := func(digest, extra string) {
		srv.mu.Lock()
		srv.checks = []byte(`{"version":1,"apps":{"kuma":{"digest":"` + digest + `","at":"2026-12-20",` + extra + `}}}`)
		srv.mu.Unlock()
		if err := cp.RefreshCatalogues(ctx, "acme"); err != nil {
			t.Fatal(err)
		}
	}
	tried := func() *templates.TrialResult {
		k, err := cp.Template(ctx, "kuma", "acme")
		if err != nil {
			t.Fatal(err)
		}
		return k.Tried
	}
	setChecks(last.Digest, `"ok":true,"why":"x"`)
	if got := tried(); got == nil || !got.OK || got.At != "2026-12-20" || got.Why != "" {
		t.Fatalf("started: %+v", got)
	}
	setChecks(last.Digest, `"ok":false,"why":"web: exited"`)
	if got := tried(); got == nil || got.OK || got.Why != "web: exited" {
		t.Fatalf("did not start: %+v", got)
	}
	setChecks("0123456789abcdef", `"ok":true`)
	if got := tried(); got != nil {
		t.Fatalf("other files: %+v", got)
	}
	if srv.checksAuth != "" {
		t.Fatal("the catalogue's token went to its checks")
	}
	srv.mu.Lock()
	srv.hits = 1
	srv.mu.Unlock()

	// Unchanged: 304, and it keeps what it had.
	if err := cp.RefreshCatalogues(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if v, _ := cp.catalogueView(ctx, "acme"); v.Templates != 1 || srv.hits != 2 {
		t.Fatalf("after 304: %+v, %d hits", v, srv.hits)
	}
	// Busy for a moment: it is asked again.
	catalogueWaits = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { catalogueWaits = []time.Duration{time.Second, 4 * time.Second} })
	srv.mu.Lock()
	srv.busy = 2
	srv.mu.Unlock()
	if err := cp.RefreshCatalogues(ctx, "acme"); err != nil {
		t.Fatal("a catalogue that was busy twice: ", err)
	}
	// Down, or serving something else: the error shows, the last copy stays.
	for _, broken := range []func(){
		func() { srv.status = http.StatusBadGateway },
		func() { srv.status, srv.body = 0, []byte(`{"version":9}`) },
		func() { srv.body = []byte(strings.Repeat(" ", templates.MaxIndexSize+10)) },
	} {
		srv.mu.Lock()
		broken()
		srv.mu.Unlock()
		if err := cp.RefreshCatalogues(ctx, "acme"); err == nil {
			t.Fatal("refresh of a broken catalogue did not fail")
		}
		if v, _ := cp.catalogueView(ctx, "acme"); v.Templates != 1 || v.Error == "" {
			t.Fatalf("broken: %+v", v)
		}
	}
	srv.mu.Lock()
	srv.body = index
	srv.mu.Unlock()
	if err := cp.RefreshCatalogues(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	if v, _ := cp.catalogueView(ctx, "acme"); v.Error != "" {
		t.Fatalf("mended: %+v", v)
	}

	// A new address starts again; turned off, its templates leave.
	moved := ts.URL + "/moved.json"
	if v, err := cp.UpdateTemplateCatalogue(ctx, "acme", state.CatalogueUpdate{URL: &moved}); err != nil || v.URL != moved || v.Templates != 1 {
		t.Fatalf("moved: %+v, %v", v, err)
	}
	if _, err := cp.UpdateTemplateCatalogue(ctx, "acme", state.CatalogueUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if all, _ := cp.Templates(ctx); len(all) != 20 {
		t.Fatalf("off: %d templates", len(all))
	}
	if _, err := cp.Template(ctx, "kuma", "acme"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("kuma when off: %v", err)
	}
	if err := cp.DeleteTemplateCatalogue(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	if list, _ := cp.TemplateCatalogues(ctx); len(list) != 2 {
		t.Fatalf("after delete: %+v", list)
	}
}

func TestCatalogueRedirects(t *testing.T) {
	https, _ := http.NewRequest(http.MethodGet, "https://example.com/b", nil)
	plain, _ := http.NewRequest(http.MethodGet, "http://example.com/b", nil)
	if httpsRedirectsOnly(https, make([]*http.Request, 1)) != nil || httpsRedirectsOnly(plain, nil) == nil ||
		httpsRedirectsOnly(https, make([]*http.Request, 5)) == nil {
		t.Fatal("redirect rule")
	}
}

// Checks come from the catalogue's own server only.
func TestCatalogueChecksAddress(t *testing.T) {
	cp := &ControlPlane{catalogueHTTP: &http.Client{Transport: failTransport{t}}}
	for _, ref := range []string{"https://evil.example/checks.json", "//evil.example/checks.json", "http://example.com/c.json", "https://u:p@example.com/c.json", "file:///etc/passwd", "%zz"} {
		if _, err := cp.getTrials(t.Context(), "https://example.com/a/index.json", ref); err == nil {
			t.Errorf("%s was fetched", ref)
		}
	}
}

type failTransport struct{ t *testing.T }

func (f failTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("asked %s", r.URL)
	return nil, errors.New("no")
}
