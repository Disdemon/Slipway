package controlplane

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
	"github.com/Disdemon/DokForge/templates"
)

const shopFile = `[services.web]
  image = "acme/shop:3"
  domains = ["shop.example.com:3000", "www.shop.example.com:3000"]
  secrets = ["SESSION_SECRET", "STRIPE_KEY", "DATABASE_URL"]
  volumes = ["uploads:/data"]
  [services.web.env]
    URL = "https://shop.example.com/"
    SENDER = "Shop <hello@shop.example.com>"
    API = "https://api.shop.example.com"
    GREETING = "Hello"
    MAILCHIMP_API_KEY = "0123456789abcdef-us1"
    REGION = "${{shared.REGION}}"
    CDN_TOKEN = "${{shared.CDN_TOKEN}}"
[services.worker]
  image = "acme/worker:latest"
  secrets = ["SESSION_SECRET"]
  volumes = ["uploads:/data"]
[databases.shop-db]
  engine = "postgres"
  version = "17"
`

func TestOwnTemplate(t *testing.T) {
	ctx := state.WithActor(context.Background(), state.Actor{Name: "sam@example.com"})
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
	for _, p := range []string{"shop", "copy", "other"} {
		if _, err := cp.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cp.DraftOwnTemplate(ctx, "shop", ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("a template of nothing: %v", err)
	}
	cdn, another := "cdn-value-123456", "another-1234"
	if _, err := cp.SetShared(ctx, "shop", "", state.EnvChange{Env: map[string]string{"REGION": "eu"}, Secrets: map[string]*string{"CDN_TOKEN": &cdn}}); err != nil {
		t.Fatal(err)
	}
	session, stripe := "9f8e7d6c5b4a39281706f5e4d3c2b1a0", "sk-live-abcdef123456"
	if view, err := cp.applyStackWith(ctx, state.Stack{Project: "shop", Name: "shop", Kind: state.StackDokForge}, shopFile, "", "", map[string]map[string]string{
		"web":    {"SESSION_SECRET": session, "STRIPE_KEY": stripe, "DATABASE_URL": "postgres://${{shop-db.POSTGRES_USER}}:${{shop-db.POSTGRES_PASSWORD}}@${{shop-db.DOKFORGE_PRIVATE_HOST}}:5432/app"},
		"worker": {"SESSION_SECRET": session},
	}); err != nil || len(view.Warnings) > 0 {
		t.Fatal(err, view.Warnings)
	}

	d, err := cp.DraftOwnTemplate(ctx, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range d.Values {
		got = append(got, v.Service+"."+v.Key+" "+v.Choice)
		if v.Secret && v.Value != "" {
			t.Errorf("%s.%s shows its value", v.Service, v.Key)
		}
	}
	want := []string{"web.CDN_TOKEN ask", "web.SESSION_SECRET new", "web.STRIPE_KEY ask", "web.API keep", "web.GREETING keep",
		"web.MAILCHIMP_API_KEY ask", "web.REGION keep", "web.SENDER keep", "web.URL keep"}
	if !slices.Equal(got, want) {
		t.Errorf("values\n%q, want\n%q", got, want)
	}
	if d.Title != "Shop" || d.Replaces || !slices.Equal(d.Domains, []string{"shop.example.com", "www.shop.example.com"}) {
		t.Errorf("draft %+v", d)
	}

	save := func(project string, choices map[string]string) (templates.Template, error) {
		return cp.SaveOwnTemplate(ctx, project, "", OwnTemplateRequest{Name: "shop", Title: "Shop", Choices: choices})
	}
	for id, choice := range map[string]string{"web.STRIPE_KEY": ChoiceKeep, "web.GONE": ChoiceAsk, "web.URL": "maybe"} {
		if _, err := save("shop", map[string]string{id: choice}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s %s: %v", id, choice, err)
		}
	}
	own, err := save("shop", map[string]string{"web.GREETING": ChoiceAsk})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{session, stripe, "cdn-value", "0123456789abcdef", "shop.example.com/", "@shop.example.com", "www."} {
		if strings.Contains(own.File, secret) {
			t.Errorf("the template has %q:\n%s", secret, own.File)
		}
	}
	for _, text := range []string{`"{{domain}}:3000"`, `"{{web_domain}}:3000"`, `URL = "https://{{domain}}/"`, `hello@{{domain}}`, `https://api.shop.example.com`,
		`GREETING = "{{greeting}}"`, `REGION = "eu"`, `SESSION_SECRET = "${{web.SESSION_SECRET}}"`, `web-uploads:/data`, `acme/shop:3`} {
		if !strings.Contains(own.File, text) {
			t.Errorf("the template lacks %q:\n%s", text, own.File)
		}
	}
	if own.Tier != templates.TierOwn || own.Saved == nil || own.Saved.By != "sam@example.com" || own.Saved.Project != "shop" {
		t.Errorf("saved %+v", own.Saved)
	}

	// It deploys into another project, with secrets of its own.
	in := map[string]string{"domain": "copy.example.com", "web_domain": "www.copy.example.com", "stripe_key": "sk-other\"1", "cdn_token": "cdn", "mailchimp_api_key": "mail"}
	if _, err := cp.DeployTemplate(ctx, "copy", "", "shop", TemplateRequest{Catalogue: templates.OwnCatalogue, Inputs: map[string]string{"domain": "copy.example.com", "web_domain": "w.example.com"}}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("without the secrets: %v", err)
	}
	dep, err := cp.DeployTemplate(ctx, "copy", "", "shop", TemplateRequest{Catalogue: templates.OwnCatalogue, Inputs: in})
	if err != nil {
		t.Fatal(err)
	}
	if dep.Stack.Template.Inputs["domain"] == "" || dep.Stack.Template.Inputs["stripe_key"] != "" || strings.Contains(dep.Stack.Content, "sk-other") {
		t.Errorf("the stack keeps %v:\n%s", dep.Stack.Template.Inputs, dep.Stack.Content)
	}
	services, err := store.ListServices(ctx, "copy", state.DefaultEnvironment)
	if err != nil {
		t.Fatal(err)
	}
	web := services[slices.IndexFunc(services, func(s state.Service) bool { return s.Name == "web" })]
	worker := services[slices.IndexFunc(services, func(s state.Service) bool { return s.Name == "worker" })]
	if web.Secrets["STRIPE_KEY"] != "sk-other\"1" || web.Spec.Env["GREETING"] != "Hello" || len(web.Secrets["SESSION_SECRET"]) != len(session) ||
		web.Secrets["SESSION_SECRET"] == session || worker.Spec.Env["SESSION_SECRET"] != "${{web.SESSION_SECRET}}" {
		t.Errorf("web %v %v, worker %v", web.Secrets, web.Spec.Env, worker.Spec.Env)
	}

	// Saved again, it is an update for the copy, which has its secrets still.
	live, err := store.ListServices(ctx, "shop", state.DefaultEnvironment)
	if err != nil {
		t.Fatal(err)
	}
	env := live[slices.IndexFunc(live, func(s state.Service) bool { return s.Name == "web" })].Spec.Env
	env["GREETING"], env["EXTRA"] = "Welcome", "1"
	if _, err := cp.SetEnv(ctx, "shop", "", "web", state.EnvChange{Env: env}); err != nil {
		t.Fatal(err)
	}
	if again, err := cp.DraftOwnTemplate(ctx, "shop", ""); err != nil || !again.Replaces ||
		!slices.ContainsFunc(again.Values, func(v OwnTemplateValue) bool { return v.Key == "GREETING" && v.Choice == ChoiceAsk }) {
		t.Errorf("draft again %+v %v", again, err)
	}
	if _, err := save("shop", map[string]string{"web.GREETING": ChoiceAsk}); err != nil {
		t.Fatal(err)
	}
	u, err := cp.AppUpdate(ctx, "copy", "", "shop")
	if err != nil || len(u.Asks) > 0 || len(u.Services) != 1 || len(u.Services[0].Changes) != 2 || u.Services[0].Changes[0].Name != "EXTRA" {
		t.Errorf("update %+v %v", u, err)
	}

	// Another project cannot take its name, and a secret typed into a plain
	// setting stops it.
	if _, err := cp.applyStackWith(ctx, state.Stack{Project: "other", Name: "app", Kind: state.StackDokForge},
		"[services.app]\nimage = \"acme/app:1\"\nsecrets = [\"TOKEN\"]\ncommand = [\"run\", \"--token=tok-123456789\"]\n", "", "", map[string]map[string]string{"app": {"TOKEN": "tok-123456789"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := save("other", nil); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "app.TOKEN") || strings.Contains(err.Error(), "tok-") {
		t.Errorf("a secret in a command: %v", err)
	}
	if _, err := cp.SetEnv(ctx, "other", "", "app", state.EnvChange{Secrets: map[string]*string{"TOKEN": &another}}); err != nil {
		t.Fatal(err)
	}
	if _, err := save("other", nil); !errors.Is(err, ErrConflict) {
		t.Errorf("another project's name: %v", err)
	}
	if err := cp.DeleteOwnTemplate(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.AppUpdate(ctx, "copy", "", "shop"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an update without its template: %v", err)
	}
	app, err := save("other", nil)
	if err != nil || len(app.Inputs) != 1 || app.Inputs[0].Kind != templates.KindSecret {
		t.Errorf("a template without a domain: %+v %v", app.Inputs, err)
	}
}

func TestOwnTemplateFromGit(t *testing.T) {
	svc := state.Service{Name: "web", Git: &state.GitSource{Repository: "https://github.com/acme/shop", Branch: "main"},
		Spec: workload.Spec{Name: "web", Image: "10.0.0.1:5000/shop-web:abc", Env: map[string]string{"A": "1"}}, PinnedNode: "n1"}
	d, err := drafted([]state.Service{svc}, state.Service{})
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := d.files(OwnTemplateRequest{Title: "Shop", Description: "A shop.", Category: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	own, err := templates.LoadOwn("shop", files)
	if err != nil || own.Parts[0].Repository != "https://github.com/acme/shop" || own.Parts[0].Image != "" || strings.Contains(own.File, "10.0.0.1") ||
		strings.Contains(own.File, "n1") || len(d.notes) != 1 {
		t.Errorf("%v %+v %q\n%s", err, own.Parts, d.notes, own.File)
	}
	svc.Git = &state.GitSource{Repository: state.UploadRepository}
	if _, err := drafted([]state.Service{svc}, state.Service{}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("uploaded source: %v", err)
	}
}
