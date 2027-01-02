package controlplane

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/movein"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// What was behind a password, a sign-in or an allowlist never becomes open to
// everyone by moving in, at its domain or at a free address.
func TestMoveInKeepsGuardedClosed(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now, ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.SetNodeMesh(ctx, "n1", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE=", "203.0.113.7:51820", cp.mesh.MaxNodes()); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	users := []state.BasicAuthUser{{Username: "team", Password: "long-enough-1"}}
	var items []*moving
	add := func(name string, at ...movein.Address) *moving {
		t.Helper()
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "nginx"}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		m := &moving{it: &movein.Item{Service: name, Addresses: at}, res: &MoveInResult{Status: MoveInMade}, project: "shop", env: state.DefaultEnvironment,
			services: map[string]string{"": name}}
		items = append(items, m)
		return m
	}
	open := add("open", movein.Address{Host: "www.example.com", Port: 80})
	locked := add("locked", movein.Address{Host: "www.example.com", Path: "/team", Port: 80, Users: users}, movein.Address{Host: "team.example.com", Port: 80, Users: users})
	sso := add("sso", movein.Address{Host: "sso.example.com", Port: 80}, movein.Address{Host: "sso.example.com", Path: "/admin", Port: 80, Guard: "a sign-in"})
	stack := &moving{it: &movein.Item{Service: "tools", Kind: movein.KindCompose, Addresses: []movein.Address{{Host: "ui.example.com", Port: 80, Service: "ui"}},
		Compose: &movein.Compose{Content: `
services:
  ui:
    image: nginx
    labels:
      - "traefik.http.routers.ui.rule=Host(` + "`ui.example.com`" + `)"
      - traefik.http.routers.ui.middlewares=office
      - traefik.http.middlewares.office.ipallowlist.sourcerange=198.51.100.0/24
`}}, res: &MoveInResult{}, project: "shop", env: state.DefaultEnvironment, services: map[string]string{}}
	if err := cp.moveInStack(ctx, stack, nil); err != nil {
		t.Fatal(err)
	}
	items = append(items, stack)
	cp.moveInAddresses(ctx, items, true)

	var hosts []string
	services, err := cp.store.ListServices(ctx, "shop", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range services {
		for _, d := range s.Domains {
			hosts = append(hosts, s.Name+" "+d.Host)
			if s.Name == "locked" && (d.Rules == nil || len(d.Rules.BasicAuth) != 1) {
				t.Errorf("%s has no password", d.Host)
			}
			if s.Name == "open" && d.Rules != nil && len(d.Rules.Paths) > 0 {
				t.Errorf("%s has %+v", d.Host, d.Rules.Paths)
			}
		}
	}
	if open.res.Try == "" || locked.res.Try == "" || sso.res.Try != "" || stack.res.Try != "" {
		t.Errorf("to try: %q %q %q %q", open.res.Try, locked.res.Try, sso.res.Try, stack.res.Try)
	}
	if len(hosts) != 4 || !slices.Contains(hosts, "open www.example.com") || !slices.Contains(hosts, "locked team.example.com") {
		t.Errorf("domains: %v", hosts)
	}
	for m, want := range map[*moving]string{locked: "www.example.com/team was left out", sso: "behind a sign-in", stack: "behind a list of allowed addresses"} {
		if got := strings.Join(m.res.Notes, "\n"); !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}
