package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/movein"
	"github.com/Disdemon/DokForge/internal/movein/moveintest"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
)

func TestMoveIn(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	const head = "1111111111111111111111111111111111111111"
	locked := true
	store := statetest.Open(t)
	cp, err := New(Config{
		DataDir:       t.TempDir(),
		Hosts:         []string{"127.0.0.1"},
		AgentEndpoint: "203.0.113.7:7443",
		ResolveBranch: func(_ context.Context, repo, _, _ string) (string, error) {
			if locked && strings.Contains(repo, "git.example.com") {
				return "", gitsource.ErrNoFile
			}
			return head, nil
		},
		ReadRepoFile: func(context.Context, string, string, string, string) ([]byte, error) { return nil, gitsource.ErrNoFile },
		Logger:       slog.New(slog.DiscardHandler),
		Now:          func() time.Time { return now },
	}, store)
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
	if _, err := store.SetNodeMesh(ctx, "n1", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE=", "203.0.113.7:51820", cp.mesh.MaxNodes()); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}

	for _, platform := range []string{"dokploy", "coolify"} {
		t.Run(platform, func(t *testing.T) {
			b, err := os.ReadFile("../movein/testdata/" + platform + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var answers map[string]json.RawMessage
			if err := json.Unmarshal(b, &answers); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				a, ok := answers[r.URL.RequestURI()]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
				}
				_, _ = w.Write(a)
			}))
			defer srv.Close()
			locked = true
			survey, err := cp.ReadMoveIn(ctx, MoveInRequest{Platform: platform, Address: srv.URL, Key: "the-key"})
			if err != nil {
				t.Fatal(err)
			}
			p := survey.Projects[0]
			e := p.Environments[0]
			shown, _ := json.Marshal(survey)
			for _, secret := range []string{"the-key", "fake-"} {
				if strings.Contains(string(shown), secret) {
					t.Errorf("%s is shown: %s", secret, shown)
				}
			}
			byName := map[string]string{}
			for _, it := range e.Items {
				byName[it.Service] = it.ID
				if it.Service == "api" && !strings.Contains(strings.Join(it.Notes, " "), "Connect it under Settings, Git") {
					t.Errorf("api: %v", it.Notes)
				}
			}
			project := platform + "-shop"
			env := e.Here
			res, err := cp.MakeMoveIn(ctx, survey.ID, MoveInMake{Project: p.ID, Environment: e.ID, Into: project, FreeAddresses: true})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range res {
				// api's repository needs a sign-in first.
				if want := map[bool]string{true: MoveInFailed, false: MoveInMade}[r.ID == byName["api"]]; r.Status != want {
					t.Errorf("%+v", r)
				}
			}
			shared, err := cp.Shared(ctx, project, env)
			if err != nil || shared.Env["SHARED_REGION"] != "eu" {
				t.Errorf("shared %+v %v", shared, err)
			}
			db, err := store.GetService(ctx, project, env, "main-db")
			if err != nil || db.Database == nil || db.Secrets["POSTGRES_PASSWORD"] != "fake-pg-pass" {
				t.Errorf("db %+v %v", db, err)
			}
			web, err := store.GetService(ctx, project, env, "web")
			if err != nil || web.Git == nil {
				t.Errorf("web %+v %v", web, err)
			}
			stack := "analytics"
			if platform == "coolify" {
				stack = "plausible"
			}
			at := project
			for _, r := range res {
				if r.ID == byName[stack] {
					at = r.Project
					if r.Domains["stats.example.com"] == "" {
						t.Errorf("domains of the stack: %v", r.Domains)
					}
					if platform == "dokploy" && !slices.Equal(r.Databases, []movein.StackDatabase{{Service: "events", Engine: "postgres"}}) {
						t.Errorf("databases of the stack: %v", r.Databases)
					}
				}
				// Only one of what has a domain needs a free address to try.
				if r.ID == byName[stack] && !strings.HasPrefix(r.Try, "https://") {
					t.Errorf("no address to try: %+v", r)
				}
			}
			st, err := cp.GetStack(ctx, at, env, stack)
			if err != nil || len(st.VariableNames) == 0 {
				t.Fatalf("stack %+v %v", st, err)
			}
			if platform == "dokploy" && at != "shop-analytics" {
				t.Errorf("two services called web are in %s", at)
			}
			if !slices.Contains(domainsOf(t, store, at, env), "stats.example.com") {
				t.Errorf("domains %v", domainsOf(t, store, at, env))
			}

			// Once it can be read, asking again makes only what is missing.
			locked = false
			res, err = cp.MakeMoveIn(ctx, survey.ID, MoveInMake{Project: p.ID, Environment: e.ID, Into: project})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range res {
				if want := map[bool]string{true: MoveInMade, false: MoveInExists}[r.ID == byName["api"]]; r.Status != want {
					t.Errorf("again: %+v", r)
				}
			}
			api, err := store.GetService(ctx, project, env, "api")
			if err != nil || !slices.Contains(domainsOf(t, store, project, env), "api.example.com") ||
				!strings.Contains(api.Spec.Env["DATABASE_URL"], "${{main-db.POSTGRES_PASSWORD}}") {
				t.Errorf("api %+v %v", api, err)
			}
			jobs, err := cp.ListCronJobs(ctx, project, env, "api")
			if err != nil || len(jobs) != 1 || jobs[0].Enabled {
				t.Errorf("jobs %+v %v", jobs, err)
			}
			if platform == "dokploy" {
				if rules, err := cp.DomainRules(ctx, project, "api.example.com"); err != nil || len(rules.BasicAuth) != 1 {
					t.Errorf("rules %+v %v", rules, err)
				}
			}
			// Both samples have the same domains, and one project has each.
			for _, name := range slices.Compact([]string{project, at}) {
				services, err := store.ListServices(ctx, name, "")
				if err != nil {
					t.Fatal(err)
				}
				if err := cp.DeleteProject(ctx, name, len(services)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	t.Run("railway", func(t *testing.T) {
		locked = false
		survey, err := cp.ReadMoveIn(ctx, MoveInRequest{Platform: "railway", Address: moveintest.Railway(t, "../movein/testdata/railway.json", "the-key").URL, Key: "the-key"})
		if err != nil {
			t.Fatal(err)
		}
		shown, _ := json.Marshal(survey)
		for _, secret := range []string{"the-key", "fake-"} {
			if strings.Contains(string(shown), secret) {
				t.Errorf("%s is shown: %s", secret, shown)
			}
		}
		p := survey.Projects[0]
		res, err := cp.MakeMoveIn(ctx, survey.ID, MoveInMake{Project: p.ID, Environment: p.Environments[0].ID, Into: "from-railway", FreeAddresses: true})
		if err != nil {
			t.Fatal(err)
		}
		made := map[string]MoveInResult{}
		for _, r := range res {
			if r.Status == MoveInMade {
				made[r.Service] = r
			} else if r.Message == "" || r.Service != "" {
				t.Errorf("%+v", r)
			}
		}
		if len(made) != 7 {
			t.Errorf("made %v of %+v", made, res)
		}
		// One that only had an address at Railway gets one to try too.
		if !strings.HasPrefix(made["web-app"].Try, "https://") || !strings.HasPrefix(made["api"].Try, "https://") || made["uptime"].Try != "" {
			t.Errorf("%+v", made)
		}
		jobs, err := cp.ListCronJobs(ctx, "from-railway", "production", "nightly")
		if err != nil || len(jobs) != 1 || jobs[0].Enabled || jobs[0].Command != "node report.js --all" {
			t.Errorf("jobs %+v %v", jobs, err)
		}
	})

	// Two that refer to each other's private name both come along.
	t.Run("each other", func(t *testing.T) {
		b, err := os.ReadFile("../movein/testdata/railway.json")
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "railway.json")
		text := strings.Replace(string(b), `"PAY_TOO": "${{api.PAY}}"},`, `"PAY_TOO": "${{api.PAY}}"}, "s-tool": {"API": "${{api.RAILWAY_PRIVATE_DOMAIN}}"},`, 1)
		text = strings.Replace(text, `"s-tool": {},`, "", 1)
		text = strings.Replace(text, `"LOG_LEVEL": "info", "WRITTEN"`, `"LOG_LEVEL": "info", "TOOL": "http://${{uptime.RAILWAY_PRIVATE_DOMAIN}}:3001", "WRITTEN"`, 1)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		survey, err := cp.ReadMoveIn(ctx, MoveInRequest{Platform: "railway", Address: moveintest.Railway(t, file, "the-key").URL, Key: "the-key"})
		if err != nil {
			t.Fatal(err)
		}
		p := survey.Projects[0]
		if _, err := cp.MakeMoveIn(ctx, survey.ID, MoveInMake{Project: p.ID, Environment: p.Environments[0].ID, Into: "each-other"}); err != nil {
			t.Fatal(err)
		}
		api, err := store.GetService(ctx, "each-other", "production", "api")
		if err != nil || !strings.HasPrefix(api.Spec.Env["TOOL"], "http://uptime.") || !strings.HasSuffix(api.Spec.Env["TOOL"], ":3001") {
			t.Errorf("api %v %v", api.Spec.Env, err)
		}
		if tool, err := store.GetService(ctx, "each-other", "production", "uptime"); err != nil || tool.Spec.Env["API"] == "" {
			t.Errorf("uptime %v %v", tool.Spec.Env, err)
		}
	})

	// Whoever closes the page finds all of it made, with what was left out.
	t.Run("nobody waits", func(t *testing.T) {
		locked = false
		survey, err := cp.ReadMoveIn(ctx, MoveInRequest{Platform: "railway", Address: moveintest.Railway(t, "../movein/testdata/railway.json", "the-key").URL, Key: "the-key"})
		if err != nil {
			t.Fatal(err)
		}
		p := survey.Projects[0]
		req := MoveInMake{Project: p.ID, Environment: p.Environments[0].ID, Into: "nobody-waits"}
		closing, closed := context.WithCancel(ctx)
		time.AfterFunc(20*time.Millisecond, closed)
		first, err := cp.MakeMoveIn(closing, survey.ID, req)
		if err != nil {
			t.Fatal(err)
		}
		again, err := cp.MakeMoveIn(ctx, survey.ID, req)
		if err != nil || len(again) != len(first) {
			t.Fatalf("%+v %v", again, err)
		}
		noted := 0
		for i, r := range again {
			if first[i].Status != MoveInMade {
				continue
			}
			noted += len(r.Notes)
			if r.Status != MoveInExists || !slices.Equal(r.Notes, first[i].Notes) || !maps.Equal(r.Domains, first[i].Domains) || r.Service != first[i].Service {
				t.Errorf("first %+v, then %+v", first[i], r)
			}
		}
		if noted == 0 {
			t.Error("nothing was left out, so this tests nothing")
		}
		// It does not begin for somebody who is gone already.
		if _, err := cp.MakeMoveIn(closing, survey.ID, MoveInMake{Project: p.ID, Environment: "none"}); !errors.Is(err, context.Canceled) {
			t.Errorf("it began: %v", err)
		}
	})

	now = now.Add(2 * time.Hour)
	if _, err := cp.MakeMoveIn(ctx, "gone", MoveInMake{}); err == nil || !strings.Contains(err.Error(), "read the old server again") {
		t.Errorf("%v", err)
	}
}

// A domain that works through a wildcard at Cloudflare would be here at once
// if DokForge made it a record.
func TestSwitchesAtOnce(t *testing.T) {
	h := newCloudflare(t, "n1")
	h.lookupHost = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "unused.example.com" {
			return nil, &net.DNSError{IsNotFound: true}
		}
		return []netip.Addr{netip.MustParseAddr("198.51.100.1")}, nil
	}
	if h.switchesAtOnce(t.Context(), "wild.example.com") {
		t.Error("without a token DokForge makes no records")
	}
	h.token()
	for host, want := range map[string]bool{
		"wild.example.com": true, "taken.example.com": false, "unused.example.com": false, "shop.elsewhere.net": false,
	} {
		if got := h.switchesAtOnce(t.Context(), host); got != want {
			t.Errorf("%s: %v, want %v", host, got, want)
		}
	}
}

func domainsOf(t *testing.T, store *state.PostgresStore, project, env string) []string {
	t.Helper()
	services, err := store.ListServices(context.Background(), project, env)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range services {
		for _, d := range s.Domains {
			out = append(out, d.Host)
		}
	}
	return out
}
