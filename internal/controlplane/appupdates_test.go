package controlplane

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/templates"
)

const wikiTemplate = `title = "Wiki"
description = "A wiki."
category = "Docs"
website = "https://example.com"
[check]
  path = "/"
[generate.wiki]
  KEY = "alnum:32"
`

const wikiOne = `[services.wiki]
  image = "example/wiki:1"
  domains = ["{{domain}}:80"]
  volumes = ["wiki-data:/data"]
  secrets = ["KEY"]
  [services.wiki.env]
    URL = "https://{{domain}}"
    MODE = "small"
    OLD = "yes"
    THEME = "light"
    API_KEY = "{{api_key}}"
[services.wiki-search]
  image = "example/search:1"
[databases.wiki-db]
  engine = "postgres"
  version = "17"
`

// wikiTwo has a newer image, a changed, a new and no old variable, a new
// input, another secret, a worker, no search and a newer database.
const wikiTwo = `[services.wiki]
  image = "example/wiki:2"
  command = ["serve", "--fast"]
  domains = ["{{domain}}:8080"]
  volumes = ["wiki-data:/data"]
  secrets = ["KEY", "SIGNING", "API_KEY"]
  [services.wiki.env]
    URL = "https://{{domain}}"
    MODE = "large"
    THEME = "dark"
    MAIL = "{{mail}}"
[services.wiki-worker]
  image = "example/wiki:2"
  command = ["work"]
[databases.wiki-db]
  engine = "postgres"
  version = "18"
`

func TestAppUpdate(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store := statetest.Open(t)
	cp, err := New(Config{DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443",
		Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }}, store)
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
	publish := func(srv *catalogueServer, meta, stack string) {
		t.Helper()
		index, err := templates.BuildIndex(fstest.MapFS{"wiki/template.toml": {Data: []byte(meta)}, "wiki/dokforge.toml": {Data: []byte(stack)}}, "Acme", "")
		if err != nil {
			t.Fatal(err)
		}
		srv.body = index
	}
	srv := &catalogueServer{}
	publish(srv, wikiTemplate+`[[inputs]]
  key = "api_key"
  label = "API key"
  kind = "text"
`, wikiOne)
	ts := httptest.NewTLSServer(srv)
	defer ts.Close()
	cp.catalogueHTTP = ts.Client()
	off := false
	if _, err := cp.UpdateTemplateCatalogue(ctx, state.DefaultCatalogue, state.CatalogueUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.AddTemplateCatalogue(ctx, state.TemplateCatalogue{ID: "acme", Title: "Acme", URL: ts.URL + "/index.json"}); err != nil {
		t.Fatal(err)
	}
	d, err := cp.DeployTemplate(ctx, "docs", "", "wiki", TemplateRequest{Catalogue: "acme", Inputs: map[string]string{"domain": "wiki.example.com", "api_key": "sk-typed"}})
	if err != nil || len(d.Stack.Warnings) > 0 {
		t.Fatalf("%+v %v", d, err)
	}
	if d.Stack.Update {
		t.Error("an update right after it was deployed")
	}
	if _, err := cp.AppUpdate(ctx, "docs", "", "wiki"); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of one that is up to date: %v", err)
	}
	// Somebody makes it theirs: another theme, a variable of their own.
	first, err := store.GetService(ctx, "docs", "", "wiki")
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"URL": "https://wiki.example.com", "MODE": "small", "OLD": "yes", "THEME": "blue", "MINE": "1", "API_KEY": "sk-newer"}
	if _, _, err := store.SetEnv(ctx, "docs", "", "wiki", state.EnvChange{Env: env}, now); err != nil {
		t.Fatal(err)
	}

	publish(srv, strings.Replace(wikiTemplate, "KEY = ", "API_KEY = \"input:api_key\"\n  SIGNING = \"hex:16\"\n  KEY = ", 1)+`[[inputs]]
  key = "api_key"
  label = "API key"
  kind = "secret"
[[inputs]]
  key = "mail"
  label = "Mail address"
  kind = "email"
`, wikiTwo)
	if err := cp.RefreshCatalogues(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	st, err := cp.GetStack(ctx, "docs", "", "wiki")
	if err != nil || !st.Update {
		t.Fatalf("no update: %+v %v", st, err)
	}
	u, err := cp.AppUpdate(ctx, "docs", "", "wiki")
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Asks) != 1 || u.Asks[0].Key != "mail" || len(u.Services) != 2 {
		t.Fatalf("%+v", u)
	}
	var wiki, worker AppUpdateService
	for _, s := range u.Services {
		if s.Name == "wiki" {
			wiki = s
		} else {
			worker = s
		}
	}
	ids := func(cs []state.HeldChange) string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Action+" "+c.ID)
		}
		return strings.Join(out, ", ")
	}
	if got := ids(wiki.Changes); got != "change setting:image, add setting:command, change variable:API_KEY, add variable:MAIL, change variable:MODE, remove variable:OLD, add variable:SIGNING" {
		t.Errorf("changes: %s", got)
	}
	if got := ids(wiki.Kept); got != "change variable:THEME" {
		t.Errorf("kept: %s", got)
	}
	if !worker.New || worker.Runs != "example/wiki:2" || worker.Name != "wiki-worker" {
		t.Errorf("worker %+v", worker)
	}
	notes := strings.Join(u.Notes, "\n")
	for _, want := range []string{"Postgres 18", "answers on port 8080 now, not 80", "no longer uses wiki-search"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes do not say %q:\n%s", want, notes)
		}
	}

	if _, err := cp.UpdateApp(ctx, "docs", "", "wiki", "other", nil); !errors.Is(err, ErrConflict) {
		t.Errorf("another revision: %v", err)
	}
	if _, err := cp.UpdateApp(ctx, "docs", "", "wiki", u.Revision, nil); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "mail") {
		t.Errorf("without the new input: %v", err)
	}
	done, err := cp.UpdateApp(ctx, "docs", "", "wiki", u.Revision, map[string]string{"mail": "me@example.com"})
	if err != nil || len(done.Warnings) > 0 || done.Update || !slices.Equal(done.Removed, []string{"wiki-search"}) {
		t.Fatalf("%+v %v", done, err)
	}
	// The key typed before is a secret now, as the person had it, and
	// nothing of the app keeps it in plain text.
	keyed, err := store.GetService(ctx, "docs", "", "wiki")
	if err != nil {
		t.Fatal(err)
	}
	if _, plain := keyed.Spec.Env["API_KEY"]; plain || keyed.Secrets["API_KEY"] != "sk-newer" {
		t.Errorf("API_KEY after the update: plain %v, %q", plain, keyed.Secrets["API_KEY"])
	}
	if kept, err := store.GetStack(ctx, "docs", "", "wiki"); err != nil || strings.Contains(kept.Content, "sk-") || len(kept.Template.Inputs["api_key"]) > 0 {
		t.Errorf("the app keeps the key: %+v %v", kept, err)
	}
	svc, err := store.GetService(ctx, "docs", "", "wiki")
	if err != nil {
		t.Fatal(err)
	}
	e := svc.Spec.Env
	if svc.Spec.Image != "example/wiki:2" || e["MODE"] != "large" || e["THEME"] != "blue" || e["MINE"] != "1" || e["MAIL"] != "me@example.com" || e["OLD"] != "" ||
		svc.Secrets["KEY"] != first.Secrets["KEY"] || len(svc.Secrets["SIGNING"]) == 0 || svc.Domains[0].Port != 80 {
		t.Errorf("after the update: %+v", svc)
	}
	if w, err := store.GetService(ctx, "docs", "", "wiki-worker"); err != nil || w.Stack != "wiki" {
		t.Errorf("worker: %+v %v", w, err)
	}
	if db, err := store.GetService(ctx, "docs", "", "wiki-db"); err != nil || db.Database.Version != "17" {
		t.Errorf("database: %+v %v", db.Database, err)
	}

	// One's own file in its place is nobody's template.
	mine, err := cp.PutStack(ctx, "docs", "", "wiki", StackRequest{Kind: state.StackDokForge, Content: done.Content + "\n# mine\n"})
	if err != nil || mine.Template != nil {
		t.Errorf("a file of one's own: %+v %v", mine.Template, err)
	}
}
