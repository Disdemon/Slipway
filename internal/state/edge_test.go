package state

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestEdgeRulesValidation(t *testing.T) {
	for _, c := range []struct {
		name  string
		rules EdgeRules
	}{
		{"a relative target", EdgeRules{Redirects: []Redirect{{To: "new"}}}},
		{"another scheme", EdgeRules{Redirects: []Redirect{{To: "ftp://example.com/"}}}},
		{"a target naming a host without a scheme", EdgeRules{Redirects: []Redirect{{From: "/a", To: "//evil.example/"}}}},
		{"a status that is not a redirect", EdgeRules{Redirects: []Redirect{{From: "/a", To: "/b", Status: 200}}}},
		{"carrying a rest that was not matched", EdgeRules{Redirects: []Redirect{{From: "/a", To: "https://x.example/*"}}}},
		{"a loop", EdgeRules{Redirects: []Redirect{{From: "/*", To: "https://shop.example.com/*"}}}},
		{"a short password", EdgeRules{BasicAuth: []BasicAuthUser{{Username: "ada", Password: "short"}}}},
		{"a user with a colon", EdgeRules{BasicAuth: []BasicAuthUser{{Username: "a:b", Password: "long-enough"}}}},
		{"a user twice", EdgeRules{BasicAuth: []BasicAuthUser{{Username: "ada"}, {Username: "ada"}}}},
		{"a header the proxy owns", EdgeRules{Headers: []HeaderRule{{Action: "set", Name: "Content-Length", Value: "1"}}}},
		{"a header without a value", EdgeRules{Headers: []HeaderRule{{Action: "set", Name: "X-A"}}}},
		{"a removed header with a value", EdgeRules{Headers: []HeaderRule{{Action: "remove", Name: "X-A", Value: "1"}}}},
		{"a header with a line break", EdgeRules{Headers: []HeaderRule{{Action: "set", Name: "X-A", Value: "a\r\nX-B: c"}}}},
		{"a header twice", EdgeRules{Headers: []HeaderRule{{Action: "set", Name: "X-A", Value: "1"}, {Action: "remove", Name: "x-a"}}}},
		{"a value that reads the environment", EdgeRules{Headers: []HeaderRule{{Action: "set", Name: "X-A", Value: "{$HOME}"}}}},
	} {
		if _, err := c.rules.Normalized("shop.example.com"); err == nil {
			t.Errorf("%s was accepted", c.name)
		}
	}

	ok, err := (&EdgeRules{
		Redirects: []Redirect{{To: "https://www.example.com/*"}},
		BasicAuth: []BasicAuthUser{{Username: "ada", Password: "correct-horse"}},
	}).Normalized("example.com")
	if err != nil {
		t.Fatal(err)
	}
	if ok.Redirects[0].From != "/*" || ok.Redirects[0].Status != 301 {
		t.Errorf("defaults: %+v", ok.Redirects[0])
	}
	u := ok.BasicAuth[0]
	if u.Password != "" || !u.PasswordSet || bcrypt.CompareHashAndPassword([]byte(u.Hash), []byte("correct-horse")) != nil {
		t.Errorf("user: %+v", u)
	}
	if empty, err := (&EdgeRules{}).Normalized("example.com"); err != nil || empty != nil {
		t.Errorf("empty rules: %+v %v", empty, err)
	}
}

// Previews are as closed as every domain of their base service, and follow
// its rules without waiting for a push.
func TestPreviewsFollowTheirBasesRules(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	// The open domain sorts before the one that gets a password.
	spec := workload.Spec{Name: "web", Image: "nginx"}
	domains := []Domain{{Host: "api.shop.example.com"}, {Host: "internal.shop.example.com"}}
	if _, _, err := s.PutService(ctx, "shop", "", spec, ServiceOptions{Domains: domains}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetPreviewSettings(ctx, "shop", &PreviewSettings{Domain: "preview.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SyncPreview(ctx, PreviewRequest{Project: "shop", RepoURL: "https://github.com/acme/shop.git", Repository: "acme/shop",
		PR: 7, Branch: "cart", Commit: strings.Repeat("1", 40)}, t0); err != nil {
		t.Fatal(err)
	}
	preview := func() *EdgeRules {
		t.Helper()
		svc, err := s.GetService(ctx, "shop", "pr-7", "web")
		if err != nil || len(svc.Domains) != 1 {
			t.Fatalf("preview = %+v, %v", svc.Domains, err)
		}
		return svc.Domains[0].Rules
	}
	if r := preview(); r != nil {
		t.Fatalf("an open base's preview has rules: %+v", r)
	}
	set := func(rules EdgeRules) {
		t.Helper()
		before := generation(t, s, "n1")
		_, change, err := s.SetDomainRules(ctx, "shop", "internal.shop.example.com", rules, t0)
		if err != nil || !slices.Contains(change.Nodes, "n1") || generation(t, s, "n1") <= before {
			t.Fatalf("set: %v, nodes %v", err, change.Nodes)
		}
	}
	password := func(want string) {
		t.Helper()
		r := preview()
		if r == nil || len(r.BasicAuth) != 1 || bcrypt.CompareHashAndPassword([]byte(r.BasicAuth[0].Hash), []byte(want)) != nil {
			t.Fatalf("the preview does not ask for %q: %+v", want, r)
		}
	}
	user := func(pw string) EdgeRules {
		return EdgeRules{BasicAuth: []BasicAuthUser{{Username: "ada", Password: pw}},
			Redirects: []Redirect{{From: "/old", To: "/new"}}}
	}
	set(user("correct-horse"))
	password("correct-horse")
	if r := preview(); len(r.Redirects) != 0 {
		t.Errorf("the preview took the base's redirects: %+v", r.Redirects)
	}
	set(user("battery-staple"))
	password("battery-staple")

	// A preview made now is closed too, though the first domain is open.
	if _, err := s.SyncPreview(ctx, PreviewRequest{Project: "shop", RepoURL: "https://github.com/acme/shop.git", Repository: "acme/shop",
		PR: 7, Branch: "cart", Commit: strings.Repeat("2", 40)}, t0); err != nil {
		t.Fatal(err)
	}
	password("battery-staple")

	set(EdgeRules{})
	if r := preview(); r != nil {
		t.Fatalf("after the password went: %+v", r)
	}
	// Rules put with the service, as dokforge.toml does, reach previews too.
	domains[1].Rules = &EdgeRules{Headers: []HeaderRule{{Action: "set", Name: "X-Robots-Tag", Value: "noindex"}}}
	if _, _, err := s.PutService(ctx, "shop", "", spec, ServiceOptions{Domains: domains}, t0); err != nil {
		t.Fatal(err)
	}
	if r := preview(); r == nil || len(r.Headers) != 1 || r.Headers[0].Value != "noindex" {
		t.Fatalf("after a put: %+v", r)
	}
}

func TestDomainRules(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	spec := workload.Spec{Name: "web", Image: "nginx"}
	opts := ServiceOptions{Domains: []Domain{{Host: "shop.example.com"}}}
	if _, _, err := s.PutService(ctx, "shop", "", spec, opts, t0); err != nil {
		t.Fatal(err)
	}
	before := generation(t, s, "n1")

	rules := EdgeRules{
		BasicAuth: []BasicAuthUser{{Username: "ada", Password: "correct-horse"}},
		Headers:   []HeaderRule{{Action: "set", Name: "X-Frame-Options", Value: "DENY"}},
	}
	svc, change, err := s.SetDomainRules(ctx, "shop", "SHOP.example.com", rules, t0)
	if err != nil || !slices.Contains(change.Nodes, "n1") || generation(t, s, "n1") <= before {
		t.Fatalf("set: %v, nodes %v", err, change.Nodes)
	}
	hash := svc.Domains[0].Rules.BasicAuth[0].Hash
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("correct-horse")) != nil {
		t.Fatalf("hash %q", hash)
	}
	// Neither the password nor its hash is ever shown.
	read, err := s.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	shown, _ := json.Marshal(read)
	if strings.Contains(string(shown), "correct-horse") || strings.Contains(string(shown), hash) || !strings.Contains(string(shown), `"password_set":true`) {
		t.Fatalf("shown: %s", shown)
	}

	// A user sent without a password keeps theirs; so does a change to the
	// service that says nothing of rules.
	keep := EdgeRules{BasicAuth: []BasicAuthUser{{Username: "ada"}}}
	if svc, _, err = s.SetDomainRules(ctx, "shop", "shop.example.com", keep, t0); err != nil || svc.Domains[0].Rules.BasicAuth[0].Hash != hash {
		t.Fatalf("kept: %v %+v", err, svc.Domains)
	}
	spec.Image = "nginx:2"
	if svc, _, err = s.PutService(ctx, "shop", "", spec, opts, t0); err != nil {
		t.Fatal(err)
	}
	if r := svc.Domains[0].Rules; r == nil || len(r.BasicAuth) != 1 || r.BasicAuth[0].Hash != hash {
		t.Fatalf("after a put: %+v", svc.Domains[0])
	}
	// A new user needs a password.
	two := EdgeRules{BasicAuth: []BasicAuthUser{{Username: "ada"}, {Username: "bob"}}}
	if _, _, err := s.SetDomainRules(ctx, "shop", "shop.example.com", two, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a user without a password: %v", err)
	}
	if _, _, err := s.SetDomainRules(ctx, "shop", "other.example.com", keep, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a domain nobody has: %v", err)
	}
	// Setting what is there changes nothing.
	gen := generation(t, s, "n1")
	if _, change, err := s.SetDomainRules(ctx, "shop", "shop.example.com", keep, t0); err != nil || len(change.Nodes) != 0 || generation(t, s, "n1") != gen {
		t.Fatalf("same again: %v %v", err, change.Nodes)
	}

	// Empty rules remove them.
	if svc, _, err = s.SetDomainRules(ctx, "shop", "shop.example.com", EdgeRules{}, t0); err != nil || !svc.Domains[0].Rules.Empty() {
		t.Fatalf("cleared: %v %+v", err, svc.Domains[0].Rules)
	}
}

func TestMaintenanceMode(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		ServiceOptions{Domains: []Domain{{Host: "shop.example.com"}}}, t0); err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "worker", Image: "busybox"}, "")

	if _, _, err := s.SetMaintenance(ctx, "shop", "", "worker", MaintenanceChange{Enabled: true}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a service without a domain: %v", err)
	}
	for _, allow := range []string{"example.com", "10.0.0.0/40"} {
		if _, _, err := s.SetMaintenance(ctx, "shop", "", "web", MaintenanceChange{Enabled: true, Allow: &[]string{allow}}, t0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("allowing %s: %v", allow, err)
		}
	}

	title, wait := "Moving house", 120
	svc, change, err := s.SetMaintenance(ctx, "shop", "", "web",
		MaintenanceChange{Enabled: true, Title: &title, RetryAfter: &wait, Allow: &[]string{"203.0.113.7", "10.0.0.0/8"}}, t0)
	if err != nil || !svc.Maintaining() || len(change.Nodes) == 0 {
		t.Fatalf("on: %v %+v", err, svc.Maintenance)
	}
	// Turning it off keeps the page, and says when it ended.
	end := t0.Add(time.Hour)
	if svc, _, err = s.SetMaintenance(ctx, "shop", "", "web", MaintenanceChange{}, end); err != nil {
		t.Fatal(err)
	}
	m := svc.Maintenance
	if svc.Maintaining() || m.Title != title || m.RetryAfter != wait || len(m.Allow) != 2 || m.EndedAt == nil || !m.EndedAt.Equal(end) {
		t.Fatalf("off: %+v", m)
	}
	// A deploy of the service leaves maintenance mode as it is.
	if _, _, err := s.SetMaintenance(ctx, "shop", "", "web", MaintenanceChange{Enabled: true}, end); err != nil {
		t.Fatal(err)
	}
	if svc, _, err = s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx:2"},
		ServiceOptions{Domains: []Domain{{Host: "shop.example.com"}}}, end); err != nil || !svc.Maintaining() {
		t.Fatalf("after a deploy: %v %+v", err, svc.Maintenance)
	}
}
