package state

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestDescribeChange(t *testing.T) {
	old := Service{
		Spec: workload.Spec{Name: "web", Image: "nginx:1.27", Env: map[string]string{"A": "1", "B": "2", "DEBUG": "1"},
			Ports: []workload.Port{{HostPort: 8080, ContainerPort: 80}}, MemoryBytes: 512 << 20},
		Secrets: map[string]string{"TOKEN": "old"},
		Domains: []Domain{{Host: "a.example.com"}},
		Git:     &GitSource{Repository: "acme/web", Branch: "main"},
	}
	if got := describeChange(Service{}, false, old); !slices.Equal(got, []string{"created"}) {
		t.Fatalf("new %v", got)
	}
	now := old
	now.Spec.Image = "nginx:1.28"
	now.Spec.Env = map[string]string{"A": "1", "B": "changed", "C": "3"}
	now.Spec.MemoryBytes = 1 << 30
	now.Spec.Ports = nil
	now.Secrets = map[string]string{"TOKEN": "new", "KEY": "k"}
	now.Domains = []Domain{{Host: "b.example.com"}}
	now.Git = &GitSource{Repository: "acme/web", Branch: "release"}
	now.PinnedNode = "n2"
	got := describeChange(old, true, now)
	want := []string{
		"image 1.27 → 1.28",
		"set variable B, C",
		"removed variable DEBUG",
		"set secret KEY, TOKEN",
		"ports 8080:80 → none",
		"memory 512 MiB → 1 GiB",
		"added domain b.example.com",
		"removed domain a.example.com",
		"branch main → release",
		"pinned to n2",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("changes\n got %q\nwant %q", got, want)
	}
	// Values never appear.
	for _, line := range got {
		if strings.Contains(line, "changed") && strings.Contains(line, "B") || strings.Contains(line, "new") {
			t.Fatalf("a value leaked: %q", line)
		}
	}
	other := old
	other.Spec.Image = "ghcr.io/acme/web@sha256:0123456789abcdef0123456789abcdef"
	if got := describeChange(old, true, other); got[0] != "image nginx:1.27 → ghcr.io/acme/web@sha256:0123456789abcdef0123456789abcdef" {
		t.Fatalf("other repo %q", got)
	}
	if got := describeChange(old, true, old); len(got) != 0 {
		t.Fatalf("nothing changed %q", got)
	}
	if imageTag("registry:5000/app") != "latest" || imageRepo("registry:5000/app:v2") != "registry:5000/app" {
		t.Fatal("image parsing")
	}
}

func TestTimeline(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "other", t0); err != nil {
		t.Fatal(err)
	}
	alice := WithActor(ctx, Actor{Name: "alice@example.com", Address: "203.0.113.7"})
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

	if _, _, err := s.PutService(alice, "shop", "", workload.Spec{Name: "web", Image: "nginx:1.27"}, ServiceOptions{}, at(1)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(alice, "shop", "", workload.Spec{Name: "web", Image: "nginx:1.28", Env: map[string]string{"MODE": "x"}}, ServiceOptions{}, at(2)); err != nil {
		t.Fatal(err)
	}
	// The second deploy was built from a commit.
	if _, err := s.pool.Exec(ctx, `INSERT INTO builds (service_id, number, source, commit, branch, trigger, title, image, status, deploy, created_at)
		SELECT id, 1, '{}', 'abc1234def', 'main', 'push', 'Say when it is back', 'x', 'succeeded', 2, $1 FROM services WHERE name = 'web'`, at(2)); err != nil {
		t.Fatal(err)
	}
	// A database's backup schedule: no deploy, a change.
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres"}}, at(3)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(alice, "shop", "", workload.Spec{Name: "db"},
		ServiceOptions{Database: &Database{Engine: "postgres", Backup: "daily"}}, at(3).Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ScaleService(ctx, "shop", "", "web", 2, at(4)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "other", "", workload.Spec{Name: "api", Image: "nginx"}, ServiceOptions{}, at(4)); err != nil {
		t.Fatal(err)
	}
	a, _, err := s.FireAlert(ctx, Alert{Rule: "service_down", Key: "service_down:shop/production/web", Subject: "shop/web is down",
		Project: "shop", Environment: "production", Service: "web", NodeID: "n1", Message: "its container exited"}, at(5))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResolveAlert(ctx, a.ID, at(9)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendAudit(ctx, AuditEntry{At: at(6), ActorKind: ActorToken, Actor: "bob@example.com", Token: "ci", Address: "198.51.100.2",
		Action: "cron.create", Project: "shop", Target: "web", Status: 201}); err != nil {
		t.Fatal(err)
	}
	// Not on the timeline: a failed request, and an action it leaves out.
	if _, err := s.AppendAudit(ctx, AuditEntry{At: at(7), ActorKind: ActorUser, Actor: "bob@example.com", Action: "cron.create",
		Project: "shop", Target: "web", Status: 400}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendAudit(ctx, AuditEntry{At: at(7), ActorKind: ActorUser, Actor: "bob@example.com", Action: "service.env.set",
		Project: "shop", Target: "web", Status: 200}); err != nil {
		t.Fatal(err)
	}
	// Nor a change to shared variables that only waits for review.
	if _, err := s.AppendAudit(ctx, AuditEntry{At: at(7), ActorKind: ActorUser, Actor: "bob@example.com", Action: "shared.set",
		Project: "shop", Status: 200, Details: []byte(`{"held":true}`)}); err != nil {
		t.Fatal(err)
	}

	events, err := s.Timeline(ctx, TimelineFilter{Project: "shop", Before: at(60)})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range events {
		lines = append(lines, e.Kind+" "+e.Title)
	}
	want := []string{"action Cron job added to web", "alert shop/web is down", "change Scaled", "change Settings changed",
		"deploy Created", "deploy Deploy #2", "deploy Created"}
	if !slices.Equal(lines, want) {
		t.Fatalf("timeline\n got %q\nwant %q", lines, want)
	}
	cron, alert, scaled, backups, deploy, created := events[0], events[1], events[2], events[3], events[5], events[6]
	if cron.Actor != "bob@example.com (token ci)" || cron.Address != "198.51.100.2" || cron.Service != "web" || cron.Environment != "production" {
		t.Fatalf("cron %+v", cron)
	}
	if alert.Status != "resolved" || alert.Until == nil || !alert.Until.Equal(at(9)) || alert.Service != "web" {
		t.Fatalf("alert %+v", alert)
	}
	if !slices.Equal(scaled.Changes, []string{"replicas 1 → 2"}) || scaled.Actor != "" {
		t.Fatalf("scaled %+v", scaled)
	}
	if !slices.Equal(backups.Changes, []string{"backups off → daily"}) || backups.Service != "db" || backups.Actor != "alice@example.com" ||
		backups.Address != "203.0.113.7" {
		t.Fatalf("backups %+v", backups)
	}
	if !slices.Equal(deploy.Changes, []string{"image 1.27 → 1.28", "set variable MODE"}) || deploy.Status != "pending" ||
		deploy.Commit != "abc1234def" || deploy.CommitTitle != "Say when it is back" || deploy.Number != 2 || deploy.Actor != "alice@example.com" || deploy.NodeID != "n1" {
		t.Fatalf("deploy %+v", deploy)
	}
	if created.Commit != "" || created.Changes != nil || created.Number != 1 || deploy.Status != "pending" {
		t.Fatalf("created %+v", created)
	}

	// Filters: a service, a time window, a limit, and a server.
	if evs, _ := s.Timeline(ctx, TimelineFilter{Project: "shop", Service: "nope", Before: at(60)}); len(evs) != 0 {
		t.Fatalf("other service %+v", evs)
	}
	if evs, _ := s.Timeline(ctx, TimelineFilter{Project: "shop", Since: at(4), Before: at(6)}); len(evs) != 2 {
		t.Fatalf("window %+v", evs)
	}
	if evs, _ := s.Timeline(ctx, TimelineFilter{Project: "shop", Environment: "staging", Before: at(60)}); len(evs) != 0 {
		t.Fatalf("staging %+v", evs)
	}
	if evs, _ := s.Timeline(ctx, TimelineFilter{Project: "shop", Limit: 2, Before: at(60)}); len(evs) != 2 || evs[0].Kind != EventAction {
		t.Fatalf("limit %+v", evs)
	}
	node, err := s.Timeline(ctx, TimelineFilter{NodeID: "n1", Before: at(60)})
	if err != nil {
		t.Fatal(err)
	}
	projects := map[string]bool{}
	for _, e := range node {
		projects[e.Project] = true
		if e.Kind == EventAction {
			t.Fatalf("a server's timeline has audit actions: %+v", e)
		}
	}
	if !projects["shop"] || !projects["other"] {
		t.Fatalf("node %+v", node)
	}
	if _, err := s.Timeline(ctx, TimelineFilter{}); err == nil {
		t.Fatal("a timeline of nothing")
	}
}
