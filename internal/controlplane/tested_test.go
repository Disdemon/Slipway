package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/templates"
)

// sendTo has every request go to one server, whatever its address says.
type sendTo struct {
	to   *url.URL
	next http.RoundTripper
}

func (s sendTo) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Host = s.to.Host
	return s.next.RoundTrip(r)
}

// Templates DokForge tests change between releases, and only with its
// signature. See docs/adr/0123-templates-between-releases.md.
func TestTestedTemplates(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	store := statetest.Open(t)
	srv := &catalogueServer{}
	ts := httptest.NewTLSServer(srv)
	defer ts.Close()
	to, _ := url.Parse(ts.URL)
	cfg := Config{DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443",
		Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
		CatalogueHTTP: &http.Client{Transport: sendTo{to, ts.Client().Transport}},
		VerifyTested: func(_ context.Context, _, signature []byte) error {
			if string(signature) != `"ours"` {
				return errors.New("the signature is not valid")
			}
			return nil
		}}
	cp, err := New(cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "docs"); err != nil {
		t.Fatal(err)
	}

	builtin, err := templates.Get("umami")
	if err != nil {
		t.Fatal(err)
	}
	image := builtin.Images[0]
	for _, i := range builtin.Images {
		if strings.Contains(i, "umami") {
			image = i
		}
	}
	const newer = "ghcr.io/umami-software/umami:99.0.0"
	runs := func(want string) {
		t.Helper()
		u, err := cp.Template(ctx, "umami", "")
		if err != nil || u.Tier != templates.TierVerified || !strings.Contains(u.File, `"`+want+`"`) {
			t.Fatalf("umami does not run %s: %v\n%s", want, err, u.File)
		}
		all, err := cp.Templates(ctx)
		if err != nil || len(all) != 20 {
			t.Fatalf("%d templates, %v", len(all), err)
		}
	}
	// publish serves umami with another image, in place of those versions of it.
	publish := func(signature string, replaces ...string) error {
		t.Helper()
		meta, err := os.ReadFile("../../templates/umami/template.toml")
		if err != nil {
			t.Fatal(err)
		}
		index, _ := json.Marshal(templates.Index{Version: 1, Title: "Tested", Templates: []templates.IndexEntry{{Name: "umami",
			Files:    map[string]string{"template.toml": strings.ReplaceAll(string(meta), "\r\n", "\n"), "dokforge.toml": strings.Replace(builtin.File, image, newer, 1)},
			Replaces: replaces}}})
		body, _ := json.Marshal(templates.Published{Version: 1, Index: string(index), Signature: json.RawMessage(signature)})
		srv.mu.Lock()
		srv.body, srv.status = body, 0
		srv.mu.Unlock()
		return cp.RefreshCatalogues(ctx, state.TestedCatalogue)
	}

	// Offline from the start, the built-in ones are there.
	srv.status = http.StatusNotFound
	if err := cp.RefreshCatalogues(ctx, state.TestedCatalogue); err == nil {
		t.Fatal("a 404 is no error")
	}
	runs(image)
	if _, err := cp.DeployTemplate(ctx, "docs", "", "umami", TemplateRequest{Inputs: map[string]string{"domain": "stats.example.com"}}); err != nil {
		t.Fatal(err)
	}

	if err := publish(`"theirs"`, builtin.Digest); err == nil {
		t.Fatal("somebody else's signature is taken")
	}
	runs(image)
	if err := publish(`"ours"`, builtin.Digest); err != nil {
		t.Fatal(err)
	}
	runs(newer)
	if v, err := cp.catalogueView(ctx, state.TestedCatalogue); err != nil || v.Templates != 1 || v.Error != "" {
		t.Fatalf("%+v %v", v, err)
	}
	// The app deployed before is offered the update, and nothing changed yet.
	if st, err := cp.GetStack(ctx, "docs", "", "umami"); err != nil || !st.Update {
		t.Fatalf("no update offered: %+v %v", st, err)
	}
	if s, err := store.GetService(ctx, "docs", "", "umami"); err != nil || s.Spec.Image != image {
		t.Fatalf("it runs %s, %v", s.Spec.Image, err)
	}
	// The server restarts without a network: it keeps what it had.
	srv.mu.Lock()
	srv.status = http.StatusBadGateway
	srv.mu.Unlock()
	if cp, err = New(cfg, store); err != nil {
		t.Fatal(err)
	}
	runs(newer)

	// After an upgrade the built-in one is newer than what was fetched, which
	// does not know of it.
	if err := publish(`"ours"`, "0123"); err != nil {
		t.Fatal(err)
	}
	runs(image)

	// Turned off, people get what came with their DokForge.
	if err := publish(`"ours"`, builtin.Digest); err != nil {
		t.Fatal(err)
	}
	runs(newer)
	off := false
	if _, err := cp.UpdateTemplateCatalogue(ctx, state.TestedCatalogue, state.CatalogueUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	runs(image)
}
