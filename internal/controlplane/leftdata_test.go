package controlplane

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/cloud"
	"github.com/Disdemon/DokForge/internal/dbcare"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// cloudRig is a control plane that rents servers, and its clock.
func cloudRig(t *testing.T) (*fakeClouds, *ControlPlane, *time.Time) {
	t.Helper()
	f, srv := newFakeClouds(t)
	now := time.Now()
	cp := provisioningCP(t, srv, func() time.Time { return now })
	if err := cp.SaveCloudToken(context.Background(), cloud.Hetzner, "htok"); err != nil {
		t.Fatal(err)
	}
	return f, cp, &now
}

// A server with a database on it is never destroyed by time alone, only once
// somebody named the database.
func TestRemoveCloudServerWithFiles(t *testing.T) {
	ctx := context.Background()
	f, cp, now := cloudRig(t)
	c, err := cp.CreateCloudServer(ctx, CreateCloudServerRequest{Provider: cloud.Hetzner, Name: "web-1", Region: "fsn1", Size: "cx22"})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := jointoken.Parse(f.token())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, tok.ID, tok.Secret, *now, state.Node{ID: "n1", EnrolledAt: *now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.CreateProject(ctx, "shop", *now); err != nil {
		t.Fatal(err)
	}
	db, _, err := cp.store.PutService(ctx, "shop", "", workload.Spec{Name: "db"},
		state.ServiceOptions{PinnedNode: "n1", Database: &state.Database{Engine: state.EnginePostgres}}, *now)
	if err != nil {
		t.Fatal(err)
	}
	would, err := cp.NodeRemoval(ctx, "n1")
	if err != nil || !would.Destroys || len(would.Files) != 1 || would.Files[0].Label != db.Label() {
		t.Fatalf("%+v, %v", would, err)
	}
	for _, remove := range []func(context.Context, string, []string) error{cp.RemoveNode, cp.DetachNode} {
		if err := remove(ctx, "n1", nil); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), db.Label()) {
			t.Fatalf("removed: %v", err)
		}
	}
	*now = now.Add(24 * time.Hour)
	cp.cloudPass(ctx)
	if !f.servers[c.ProviderID] {
		t.Fatal("destroyed all the same")
	}
	if err := cp.RemoveNode(ctx, "n1", []string{db.Label()}); err != nil {
		t.Fatal(err)
	}
	cp.cloudPass(ctx)
	if f.servers[c.ProviderID] {
		t.Fatal("still there, and waits for a database that does not move")
	}
}

// A server is written down before its provider is asked for it, so that one
// whose answer was lost is not paid for unseen.
func TestCloudServerWithoutAnswer(t *testing.T) {
	ctx := context.Background()
	f, cp, now := cloudRig(t)
	order := func(name, making string) (state.CloudServer, error) {
		f.mu.Lock()
		f.making = making
		f.mu.Unlock()
		return cp.CreateCloudServer(ctx, CreateCloudServerRequest{Provider: cloud.Hetzner, Name: name, Region: "fsn1", Size: "cx22"})
	}
	get := func(name string) state.CloudServer {
		t.Helper()
		c, err := cp.store.CloudServer(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	if _, err := order("no", "refuse"); err == nil || !strings.Contains(err.Error(), "server limit reached") {
		t.Fatalf("refused: %v", err)
	}
	if _, err := cp.store.CloudServer(ctx, "no"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("one that was refused is kept: %v", err)
	}

	lost, err := order("lost", "lost")
	if err != nil || lost.Status != state.CloudCreating || lost.ProviderID != "" || !strings.Contains(lost.Message, "looks for it") {
		t.Fatalf("%+v, %v", lost, err)
	}
	if err := cp.RemoveCloudServer(ctx, lost.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("forgotten while it may still be made: %v", err)
	}
	cp.cloudPass(ctx)
	if c := get("lost"); c.Status != state.CloudCreating {
		t.Fatalf("too soon: %+v", c)
	}
	*now = now.Add(2 * time.Minute)
	cp.cloudPass(ctx)
	if c := get("lost"); c.Status != state.CloudBooting || !f.servers[c.ProviderID] || c.IPv4 == "" {
		t.Fatalf("not found: %+v", c)
	}

	// One that is removed before anybody looked is destroyed too.
	again, err := order("again", "lost")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Minute)
	before := len(f.servers)
	if err := cp.RemoveCloudServer(ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	if len(f.servers) != before-1 {
		t.Fatalf("left running: %v", f.servers)
	}

	if _, err := order("never", "down"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Minute)
	cp.cloudPass(ctx)
	if c := get("never"); c.Status != state.CloudCreating {
		t.Fatalf("%+v", c)
	}
	*now = now.Add(cloudUnmade)
	cp.cloudPass(ctx)
	if c := get("never"); c.Status != state.CloudFailed || !strings.Contains(c.Message, "did not make it") {
		t.Fatalf("%+v", c)
	}
	if err := cp.RemoveCloudServer(ctx, "never"); err != nil {
		t.Fatal(err)
	}
}

// After a restart of dokd, servers are told the addresses it knew, and not
// that there are none.
func TestAddressesOutliveDokd(t *testing.T) {
	g := newCareRig(t)
	records := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, n := range g.doc("n4").GetMesh().GetNetworks() {
			for _, r := range n.GetRecords() {
				out[r.GetName()] = r.GetAddress()
			}
		}
		return out
	}
	want := records()
	if len(want) == 0 {
		t.Fatal("web on n4 cannot reach db on n1")
	}
	cp, err := New(Config{DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443",
		Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return g.now }}, g.cp.store)
	if err != nil {
		t.Fatal(err)
	}
	old := g.cp.reports.workloads("n1")
	g.cp = cp
	if got := records(); !maps.Equal(got, want) {
		t.Fatalf("after a restart %v, not %v", got, want)
	}
	// The same again is no news, so nothing is sent around.
	generation := mustNode(t, cp, "n4").Generation
	g.report("n1", &agentv1.ReportStatusRequest{Workloads: slices.Collect(maps.Values(old))})
	if now := mustNode(t, cp, "n4").Generation; now != generation {
		t.Errorf("told n4 about nothing new: %d, then %d", generation, now)
	}

	// An agent that started just now has not looked yet.
	g.report("n1", &agentv1.ReportStatusRequest{})
	if got := records(); !maps.Equal(got, want) || len(cp.reports.workloads("n1")) != len(old) {
		t.Fatalf("after an empty report %v, not %v", got, want)
	}
	// One that did and found none says so, with what it was told.
	g.report("n1", &agentv1.ReportStatusRequest{Generation: 5})
	if got := records(); len(got) != 0 {
		t.Fatalf("still %v", got)
	}
}

// A change of a password that broke off is settled: the database gets the
// one of its variables.
func TestPasswordChangeCutOff(t *testing.T) {
	g := newCareRig(t)
	ctx := context.Background()
	old := g.db().Secrets["POSTGRES_PASSWORD"]

	// dokd stopped after it told the database.
	if err := g.cp.store.PendPasswords(ctx, g.db(), map[string]string{"POSTGRES_PASSWORD": "fresh"}); err != nil {
		t.Fatal(err)
	}
	g.told = nil
	g.run()
	g.says("db password")
	if svc := g.db(); svc.PendingPasswords != nil || svc.Secrets["POSTGRES_PASSWORD"] != old {
		t.Fatal("not settled")
	}

	// The database did not answer, so it is not known what it has.
	g.fails = "password"
	if _, err := g.cp.ChangePassword(ctx, "shop", "", "db"); err == nil || !strings.Contains(err.Error(), "puts the old one back") {
		t.Fatalf("%v", err)
	}
	if svc := g.db(); svc.PendingPasswords == nil || svc.Secrets["POSTGRES_PASSWORD"] != old {
		t.Fatal("the new password is forgotten")
	}
	g.run()
	if g.db().PendingPasswords == nil {
		t.Fatal("settled without an answer")
	}
	g.fails = ""
	g.now = g.now.Add(2 * time.Minute)
	g.run()
	if g.db().PendingPasswords != nil {
		t.Fatal("not settled after it answers again")
	}
	if _, err := g.cp.ChangePassword(ctx, "shop", "", "db"); err != nil || g.db().Secrets["POSTGRES_PASSWORD"] == old {
		t.Fatalf("cannot be changed any more: %v", err)
	}
}

// Undoing an upgrade goes on until the older version runs, and nobody is
// stuck with it meanwhile.
func TestUndoingAnUpgradeIsTriedAgain(t *testing.T) {
	g := newCareRig(t)
	g.start("18", true)
	g.run()
	g.start("18", false)
	run := g.cp.care.run
	g.cp.care.run = func(ctx context.Context, s string, c dbcare.Command) (string, int, error) {
		if s == "db" && strings.Contains(c.Input, "'writes '") && !strings.Contains(c.Input, "ALTER SYSTEM") {
			g.broken = "postgres:1" // from the switch on neither starts: the disk is full
		}
		return run(ctx, s, c)
	}
	g.run()
	g.cp.care.run = run
	stuck := g.db()
	if g.last().Status != state.UpgradeUndoing || stuck.Deploy.Status != state.DeployFailed {
		t.Fatalf("%+v, deploy %+v", g.last(), stuck.Deploy)
	}
	g.run()
	if n := g.db().Deploy.Number; n != stuck.Deploy.Number {
		t.Fatalf("tried again at once: deploy %d, then %d", stuck.Deploy.Number, n)
	}
	g.now = g.now.Add(stuckWait + time.Second)
	g.run()
	if n := g.db().Deploy.Number; n != stuck.Deploy.Number+1 {
		t.Fatalf("not tried again: deploy %d, then %d", stuck.Deploy.Number, n)
	}
	g.broken = ""
	g.now = g.now.Add(time.Hour)
	g.run()
	if svc := g.db(); g.last().Status != state.UpgradeFailed || svc.Deploy.Status != state.DeploySucceeded || svc.Database.Version != "17" {
		t.Fatalf("%+v, %+v", g.last(), svc.Deploy)
	}
}

// A database made on files that were there before says so to the agent.
func TestUseLeftDatabaseNeedsItsFiles(t *testing.T) {
	g := newCareRig(t)
	ctx := context.Background()
	for _, name := range []string{"web", "db"} {
		if err := g.cp.DeleteService(ctx, "shop", "", name); err != nil {
			t.Fatal(err)
		}
	}
	list, err := g.cp.LeftDatabases(ctx, "shop", "")
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v, %v", list, err)
	}
	if _, err := g.cp.UseLeftDatabase(ctx, "shop", "", list[0].ID, "", ""); err != nil {
		t.Fatal(err)
	}
	needs := func() string {
		t.Helper()
		for _, w := range g.doc("n1").GetWorkloads() {
			if w.GetName() == "shop-db" {
				return w.GetNeedsVolume()
			}
		}
		t.Fatal("not on n1")
		return ""
	}
	if got := needs(); got != "shop-db-data" {
		t.Fatalf("needs %q", got)
	}
	g.run()
	if got := needs(); got != "" {
		t.Fatalf("it ran, and still needs %q", got)
	}
}
