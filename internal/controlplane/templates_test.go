package controlplane

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
	"github.com/Disdemon/DokForge/internal/workload"
	"github.com/Disdemon/DokForge/templates"
)

func TestDeployTemplate(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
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
	if _, err := cp.CreateProject(ctx, "cms"); err != nil {
		t.Fatal(err)
	}

	list, err := cp.Templates(ctx)
	if err != nil || len(list) != 20 {
		t.Fatalf("%d templates, %v", len(list), err)
	}
	if _, err := cp.Template(ctx, "nope", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("template nope: %v", err)
	}
	if _, err := cp.DeployTemplate(ctx, "cms", "", "directus", TemplateRequest{Inputs: map[string]string{"domain": "cms.example.com"}}); !errors.Is(err, ErrInvalidArgument) ||
		!strings.Contains(err.Error(), "admin_email") {
		t.Fatalf("without an admin email: %v", err)
	}

	inputs := map[string]string{"domain": "cms.example.com", "admin_email": "me@example.com"}
	d, err := cp.DeployTemplate(ctx, "cms", "", "directus", TemplateRequest{Inputs: inputs})
	if err != nil {
		t.Fatal(err)
	}
	if d.Stack.Name != "directus" || d.Stack.Kind != state.StackDokForge || !slices.Equal(d.Stack.Services, []string{"directus", "directus-db"}) ||
		len(d.Stack.Warnings) > 0 {
		t.Fatalf("stack %+v", d.Stack)
	}
	if len(d.Credentials) != 1 || d.Credentials[0].Key != "ADMIN_PASSWORD" || !strings.Contains(d.Notes, "sign in as me@example.com") {
		t.Fatalf("deploy %+v", d)
	}
	svc, err := store.GetService(ctx, "cms", "", "directus")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(svc.SecretKeys, "SECRET") || svc.Secrets["ADMIN_PASSWORD"] != d.Credentials[0].Value ||
		svc.Domains[0].Host != "cms.example.com" || svc.Spec.Env["ADMIN_EMAIL"] != "me@example.com" {
		t.Fatalf("service %+v", svc)
	}
	if strings.Contains(d.Stack.Content, d.Credentials[0].Value) {
		t.Fatal("the stack's file holds a generated secret")
	}
	db, err := store.GetService(ctx, "cms", "", "directus-db")
	if err != nil || db.Database == nil || db.Database.Engine != "postgres" {
		t.Fatalf("database %+v %v", db, err)
	}

	// Applying the stack again keeps the secrets made when it was deployed.
	if v, err := cp.ApplyStack(ctx, "cms", "", "directus"); err != nil || len(v.Warnings) > 0 {
		t.Fatalf("apply again: %+v %v", v, err)
	}
	if again, _ := store.GetService(ctx, "cms", "", "directus"); again.Secrets["ADMIN_PASSWORD"] != d.Credentials[0].Value {
		t.Fatal("applying again changed the admin password")
	}

	// Once per environment: its services have fixed names.
	if _, err := cp.DeployTemplate(ctx, "cms", "", "directus", TemplateRequest{Inputs: inputs}); !errors.Is(err, ErrInvalidArgument) ||
		!strings.Contains(err.Error(), "already has a stack directus") {
		t.Fatalf("again: %v", err)
	}
	if _, err := cp.DeployTemplate(ctx, "cms", "", "directus", TemplateRequest{Stack: "second", Inputs: inputs}); !errors.Is(err, ErrInvalidArgument) ||
		!strings.Contains(err.Error(), "already has a service directus") {
		t.Fatalf("again under another name: %v", err)
	}
	if _, err := cp.DeployTemplate(ctx, "nope", "", "umami", TemplateRequest{Inputs: map[string]string{"domain": "a.example.com"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("into a project that does not exist: %v", err)
	}
}

// Every community app is deployed, each into a project of its own: none of
// its services may be left out, whatever else it needs to run.
func TestDeployEveryCommunityTemplate(t *testing.T) {
	ctx := context.Background()
	all, err := templates.Load(os.DirFS("../../catalogue/templates"))
	if err != nil {
		t.Fatal(err)
	}
	const parts = 4
	for part := range parts {
		t.Run(strconv.Itoa(part), func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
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
			for i, tp := range all {
				if i%parts != part {
					continue
				}
				if _, err := cp.CreateProject(ctx, tp.Name); err != nil {
					t.Fatal(err)
				}
				inputs := map[string]string{}
				for _, in := range tp.Inputs {
					switch in.Kind {
					case "domain":
						inputs[in.Key] = strings.ReplaceAll(in.Key, "_", "-") + "." + tp.Name + ".example.com"
					case "email":
						inputs[in.Key] = "me@example.com"
					case templates.KindSecret:
						inputs[in.Key] = "typed-" + in.Key
					default:
						inputs[in.Key] = cmp.Or(in.Default, "example")
					}
				}
				r, err := tp.Render(inputs)
				if err != nil {
					t.Errorf("%s: %v", tp.Name, err)
					continue
				}
				st := state.Stack{Project: tp.Name, Name: tp.Name, Kind: state.StackDokForge}
				view, err := cp.applyStackWith(ctx, st, r.Content, "", "", r.Secrets)
				if err != nil || len(view.Warnings) > 0 {
					t.Errorf("%s: %v %q", tp.Name, err, view.Warnings)
				}
				// Each service is as its template has it, or an update
				// would take what DokForge made of it for a choice of the
				// person's and keep it. Here every field changes.
				plans, _, err := cp.stackPlans(ctx, st, r.Content, "", "")
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range plans {
					if p.Database != nil {
						continue
					}
					to := workload.Spec{Name: p.Name, Image: "example/other:9", User: "77", Command: []string{"other"}}
					u, err := store.PreviewUpdate(ctx, tp.Name, "", p.Name, state.SpecUpdate{From: p.Spec, To: to})
					if err != nil || len(u.Kept) > 0 {
						t.Errorf("%s: an update keeps %+v of %s, %v", tp.Name, u.Kept, p.Name, err)
					}
				}
				// Whoever has the app can save it as a template of their own,
				// without its secrets.
				own, err := cp.SaveOwnTemplate(ctx, tp.Name, "", OwnTemplateRequest{Name: "saved", Title: tp.Title, Choices: map[string]string{}})
				if err != nil {
					t.Errorf("%s: save it: %v", tp.Name, err)
					continue
				}
				if err := store.DeleteOwnTemplate(ctx, "saved"); err != nil {
					t.Fatal(err)
				}
				for svc, keys := range r.Secrets {
					for k, v := range keys {
						if strings.Contains(own.File, v) {
							t.Errorf("%s: the saved template has the secret %s.%s", tp.Name, svc, k)
						}
					}
				}
				if len(own.Parts) != len(tp.Parts) {
					t.Errorf("%s: saved %d parts of %d", tp.Name, len(own.Parts), len(tp.Parts))
				}
			}
		})
	}
}
