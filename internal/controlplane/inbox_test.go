package controlplane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/upgrade"
	"github.com/Disdemon/DokForge/internal/version"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestInbox(t *testing.T) {
	// Later than the database's clock, which says when a member's inbox
	// starts.
	now := time.Date(2027, 6, 1, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	member := func(email, role string, projects ...string) state.User {
		t.Helper()
		u, err := cp.store.CreateUser(ctx, state.User{ID: "usr_" + role + email[:1], Email: email, Role: role, CreatedAt: now, PasswordHash: "x",
			AllProjects: projects == nil, Projects: projects}, false)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	admin, dev, viewer := member("a@example.test", state.RoleAdmin), member("d@example.test", state.RoleDeveloper), member("v@example.test", state.RoleViewer)
	blogger := member("b@example.test", state.RoleDeveloper, "blog")
	box := func(u state.User) (ids, unread []string) {
		t.Helper()
		b, err := cp.Inbox(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range b.Items {
			what := strings.Join(strings.Fields(it.Kind+" "+it.Rule+" "+it.Subject), " ")
			if it.Open {
				what += " open"
			}
			ids = append(ids, what)
			if !it.Read {
				unread = append(unread, it.ID)
			}
		}
		if b.Unread != len(unread) {
			t.Errorf("%d unread, but says %d", len(unread), b.Unread)
		}
		return ids, unread
	}
	expect := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	fire := func(a state.Alert) state.Alert {
		t.Helper()
		now = now.Add(time.Minute)
		a, _, err := cp.store.FireAlert(ctx, a, now)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	ids, _ := box(admin)
	expect("at first", ids)

	web := fire(state.Alert{Rule: RuleServiceDown, Key: "k1", Subject: "shop/web", Project: "shop", Service: "web", Message: "down"})
	fire(state.Alert{Rule: RuleDiskFull, Key: "n1", Subject: "server box-1", NodeID: "n1", Message: "full"})
	now = now.Add(time.Minute)
	if _, _, err := cp.store.ResolveAlert(ctx, web.ID, now); err != nil {
		t.Fatal(err)
	}
	plan := func(alert int64) state.Plan {
		t.Helper()
		now = now.Add(time.Minute)
		p, err := cp.store.CreatePlan(ctx, state.Plan{Project: "shop", Service: "web", Summary: "Restart it.", Steps: []state.PlanStep{}, Status: state.PlanProposed, AlertID: alert}, now)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// An agent's plan that a policy lets run is that person's own doing; one
	// DokForge made about an alert is news.
	for _, alert := range []int64{0, web.ID} {
		if _, err := cp.store.MovePlan(ctx, plan(alert).ID, []state.PlanStatus{state.PlanProposed}, state.PlanRunning, "policy", true, now); err != nil {
			t.Fatal(err)
		}
	}
	plan(0)
	cp.upgrades = newUpgrades(UpgradeConfig{}, t.TempDir())
	old := version.Version
	version.Version = "v0.1.0"
	t.Cleanup(func() { version.Version = old })
	cp.upgrades.latest = &upgrade.Release{Version: "v0.2.0", Published: now.Add(-24 * time.Hour)}

	// Everyone sees what they can reach, and is asked what they may decide.
	ids, unread := box(admin)
	expect("an admin", ids, "approval shop/web open", "approval shop/web", "alert disk_full server box-1 open", "alert service_down shop/web", "update v0.2.0 open")
	expect("all of it new", unread, "plan:3", "plan:2", "alert:2", "alert:1", "update:v0.2.0")
	ids, _ = box(dev)
	expect("a developer", ids, "approval shop/web open", "approval shop/web", "alert disk_full server box-1 open", "alert service_down shop/web")
	ids, _ = box(viewer)
	expect("a viewer", ids, "alert disk_full server box-1 open", "alert service_down shop/web")
	ids, _ = box(blogger)
	expect("someone in another project", ids, "alert disk_full server box-1 open")

	// Reading one is one person's.
	read := func(u state.User, to time.Time, items ...string) {
		t.Helper()
		for range 2 {
			if err := cp.MarkInboxRead(ctx, u.ID, items, to); err != nil {
				t.Fatal(err)
			}
		}
	}
	read(admin, time.Time{}, "alert:1")
	_, unread = box(admin)
	expect("one read", unread, "plan:3", "plan:2", "alert:2", "update:v0.2.0")
	_, unread = box(dev)
	expect("not by the other", unread, "plan:3", "plan:2", "alert:2", "alert:1")

	// Everything up to a time, which leaves what came since; the release is
	// read by name, as it may be heard of late.
	seen := now
	fire(state.Alert{Rule: RuleServiceDown, Key: "k1", Subject: "shop/web", Project: "shop", Service: "web", Message: "down again"})
	read(admin, seen)
	_, unread = box(admin)
	expect("read up to then", unread, "alert:3", "update:v0.2.0")
	read(admin, now.Add(time.Hour), "update:v0.2.0")
	_, unread = box(admin)
	expect("all read", unread)
	fire(state.Alert{Rule: RuleMemoryHigh, Key: "k1", Subject: "shop/web", Project: "shop", Service: "web", Message: "high"})
	_, unread = box(admin)
	expect("the future is not read", unread, "alert:4")

	for _, bad := range [][]string{nil, {"alert:x"}, {"alert:1; drop"}, make([]string, MaxInboxRead+1)} {
		if err := cp.MarkInboxRead(ctx, admin.ID, bad, time.Time{}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%d items: %v", len(bad), err)
		}
	}

	// What was read goes with its alert.
	if err := cp.store.PruneAlerts(ctx, now); err != nil {
		t.Fatal(err)
	}
	if r, err := cp.store.InboxRead(ctx, admin.ID); err != nil || r.Items["alert:1"] || !r.Items["update:v0.2.0"] {
		t.Errorf("after pruning: %+v, %v", r, err)
	}

	// However many plans other projects have since, theirs is there.
	now = now.Add(time.Minute)
	if _, err := cp.store.CreatePlan(ctx, state.Plan{Project: "blog", Service: "site", Steps: []state.PlanStep{}, Status: state.PlanProposed}, now); err != nil {
		t.Fatal(err)
	}
	for range 101 {
		plan(0)
	}
	ids, _ = box(blogger)
	expect("someone in a quieter project", ids, "approval blog/site open", "alert disk_full server box-1 open")
	none := state.User{Role: state.RoleDeveloper}
	for _, c := range []struct {
		u    state.User
		want string
	}{{admin, "shop"}, {blogger, "blog"}, {none, ""}} {
		plans, err := cp.ListPlans(ctx, state.PlanFilter{Projects: c.u.OnlyProjects(), Limit: 1})
		if err != nil || len(plans) != min(len(c.want), 1) || len(plans) == 1 && plans[0].Project != c.want {
			t.Errorf("the newest plan for %s: %+v, %v; want one of %q", c.u.Email, plans, err, c.want)
		}
	}
}

// A failed build makes no deploy, and still has to reach someone.
func TestFailedBuildAlerts(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	if _, _, err := cp.store.SetBuilder(ctx, "n1", &state.BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	svc, _, err := cp.store.PutService(ctx, "shop", "", workload.Spec{Name: "api"}, state.ServiceOptions{PinnedNode: "n1", Git: &state.GitSource{Repository: "https://github.com/acme/api", Branch: "main"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	build := func(status state.BuildStatus, message string) {
		t.Helper()
		now = now.Add(time.Minute)
		b, _, err := cp.store.QueueBuild(ctx, svc.ID, state.BuildRequest{Commit: strings.Repeat("a", 40), Trigger: state.TriggerManual}, now)
		if err != nil {
			t.Fatal(err)
		}
		if status == state.BuildQueued {
			return
		}
		if _, err := cp.store.UpdateBuild(ctx, "n1", svc.WorkloadName(), b.Number, state.BuildUpdate{Status: status, Message: message}, now); err != nil {
			t.Fatal(err)
		}
	}
	firing := func() (out []string) {
		t.Helper()
		if err := checkAndSend(cp); err != nil {
			t.Fatal(err)
		}
		list, err := cp.ListAlerts(ctx, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			if a.Service == "api" {
				out = append(out, a.Rule+": "+a.Message)
			}
		}
		return out
	}
	build(state.BuildFailed, "npm run build exited with 1")
	want := "deploy_failed: Build #1 of shop/api failed: npm run build exited with 1."
	if got := firing(); len(got) != 1 || got[0] != want {
		t.Fatalf("a failed build: %q", got)
	}
	build(state.BuildQueued, "")
	if got := firing(); len(got) != 1 || got[0] != want {
		t.Errorf("while the next one waits: %q", got)
	}
	build(state.BuildSucceeded, "")
	if got := firing(); len(got) != 1 || got[0] != want {
		t.Errorf("while its deploy goes out: %q", got)
	}
	built, err := cp.store.GetService(ctx, "shop", "", "api")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.FinishDeploy(ctx, svc.ID, built.Deploy.Number, state.DeploySucceeded, "", now); err != nil {
		t.Fatal(err)
	}
	if got := firing(); len(got) != 0 {
		t.Errorf("once it is out: %q", got)
	}
}
