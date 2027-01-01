package controlplane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/failover"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// copyRig has the Postgres database shop/db on n1, an app on n4, and two
// more servers.
type copyRig struct {
	*moveRig
	// patroni is what each server's copy says; nil for none.
	patroni map[string]*agentv1.DatabaseCopy
	orders  []string // server, workload and command
	refuse  string   // orders with this in them fail
}

func newCopyRig(t *testing.T) *copyRig {
	t.Helper()
	g := &copyRig{moveRig: &moveRig{t: t, now: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC), subs: map[string]*subscription{}},
		patroni: map[string]*agentv1.DatabaseCopy{}}
	g.cp = newControlPlane(t, func() time.Time { return g.now })
	g.cp.seconds.run = func(node, workload string, command []string, input string) (string, error) {
		line := node + " " + workload + " " + strings.Join(command, " ")
		g.orders = append(g.orders, line)
		if g.refuse != "" && strings.Contains(line, g.refuse) {
			return "", errors.New("refused")
		}
		if slices.Equal(command, failover.Look) {
			return "trixie\n0\n", nil
		}
		return input, nil
	}
	ctx := context.Background()
	if err := g.cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: g.now,
		ExpiresAt: g.now.Add(time.Hour), UsesLeft: 5}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"n1", "n2", "n3", "n4", "n5"} {
		if _, err := g.cp.store.EnrollNode(ctx, "tok", "s", g.now, state.Node{ID: id, Hostname: "srv-" + id[1:], EnrolledAt: g.now.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		if _, err := g.cp.store.SetNodeMesh(ctx, id, "key-"+id, id+".example.com:51820", 64); err != nil {
			t.Fatal(err)
		}
		g.back(id)
	}
	if _, err := g.cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cp.PutService(ctx, "shop", "", workload.Spec{Name: "db"},
		state.ServiceOptions{PinnedNode: "n1", Database: &state.Database{Engine: state.EnginePostgres, Version: "17"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, state.ServiceOptions{PinnedNode: "n4"}); err != nil {
		t.Fatal(err)
	}
	g.settle()
	return g
}

func (g *copyRig) db() state.Service {
	g.t.Helper()
	svc, err := g.cp.store.GetService(context.Background(), "shop", "", "db")
	if err != nil {
		g.t.Fatal(err)
	}
	return svc
}

func (g *copyRig) back(node string) {
	g.subs[node] = g.cp.hub.subscribe(node, g.now, true, true, true, true, true, true, true, true, true, true)
	g.cp.hub.runsCopies(node, true)
}

func (g *copyRig) lose(node string) {
	g.cp.hub.unsubscribe(g.subs[node], g.now)
	delete(g.subs, node)
	delete(g.patroni, node)
}

// settle has every connected server run what it is told to, and dokd look
// after second copies, until nothing changes.
func (g *copyRig) settle() {
	g.t.Helper()
	for range 4 {
		for _, id := range []string{"n1", "n2", "n3", "n4", "n5"} {
			if g.subs[id] != nil {
				g.obey(id)
			}
		}
		if err := g.cp.sweepFailovers(context.Background()); err != nil {
			g.t.Fatal(err)
		}
	}
}

// obey has a server run what it is told to, but for what is held.
func (g *copyRig) obey(node string) {
	g.t.Helper()
	before := g.cp.reports.workloads(node)
	req := &agentv1.ReportStatusRequest{}
	for i, w := range g.doc(node).GetWorkloads() {
		if old := before[w.GetName()]; w.GetHold() && old != nil {
			req.Workloads = append(req.Workloads, old)
			continue
		}
		st := &agentv1.WorkloadStatus{Name: w.GetName(), ContainerId: "c", SpecHash: workload.FromProto(w).Hash(),
			State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, Address: "10.99." + node[1:] + "." + string(rune('5'+i))}
		if w.GetCopy() {
			if st.Copy = g.patroni[node]; st.Copy == nil {
				st.Copy = &agentv1.DatabaseCopy{Error: "Patroni does not answer"}
			}
		}
		req.Workloads = append(req.Workloads, st)
	}
	g.report(node, req)
}

// leads has a server's copy be the main one, and the other follow it in step.
func (g *copyRig) leads(main, second string, timeline uint32) {
	names := map[string]string{}
	for _, p := range g.db().Failover.Copies {
		names[p.NodeID] = failover.CopyName("db", p.N)
	}
	members := []*agentv1.DatabaseMember{{Name: names[main], Role: "leader", State: "running"}}
	if second != "" {
		members = append(members, &agentv1.DatabaseMember{Name: names[second], Role: "sync_standby", State: "streaming"})
		g.patroni[second] = &agentv1.DatabaseCopy{State: "streaming", Timeline: timeline, Members: members}
	}
	g.patroni[main] = &agentv1.DatabaseCopy{State: "running", Main: true, Timeline: timeline, Members: members}
}

func (g *copyRig) stage(want state.FailoverStage) state.Service {
	g.t.Helper()
	svc := g.db()
	if svc.Failover == nil || svc.Failover.Stage != want {
		g.t.Fatalf("stage %+v, want %s", svc.Failover, want)
	}
	return svc
}

// turnOn takes the database to two copies in step on n1 and n2.
func (g *copyRig) turnOn() {
	g.t.Helper()
	if _, err := g.cp.SetFailover(context.Background(), "shop", "", "db", "srv-2", "srv-3"); err != nil {
		g.t.Fatal(err)
	}
	g.stage(state.FailoverPreparing)
	g.settle()
	g.stage(state.FailoverSwitching)
	g.leads("n1", "", 1)
	g.settle()
	g.stage(state.FailoverCopying)
	g.leads("n1", "n2", 1)
	g.settle()
	g.stage(state.FailoverOn)
}

func (g *copyRig) workloads(node string) map[string]*agentv1.Workload {
	g.t.Helper()
	out := map[string]*agentv1.Workload{}
	for _, w := range g.doc(node).GetWorkloads() {
		out[w.GetName()] = w
	}
	return out
}

// names are the names a server's DNS answers in the environment, with how
// many addresses each has.
func (g *copyRig) names(node string) map[string]int {
	g.t.Helper()
	out := map[string]int{}
	for _, n := range g.doc(node).GetMesh().GetNetworks() {
		for _, r := range n.GetRecords() {
			out[r.GetName()]++
		}
	}
	return out
}

func TestFailoverStages(t *testing.T) {
	g := newCopyRig(t)
	if _, err := g.cp.SetFailover(context.Background(), "shop", "", "db", "", ""); err != nil {
		t.Fatal(err)
	}
	f := g.stage(state.FailoverPreparing).Failover
	if len(f.Copies) != 2 || f.Copies[0].NodeID != "n1" || len(f.Keepers) != 3 || len(f.Nodes()) != 3 {
		t.Fatalf("parts %+v", f)
	}
	// The database runs as it did, and its name still leads to it.
	w := g.workloads("n1")
	if db := w["shop-db"]; db.GetService() != "db" || db.GetCopy() || !strings.HasPrefix(db.GetImage(), "postgres:17") {
		t.Fatalf("database while preparing: %v", db)
	}
	if w["shop-db-proxy"].GetService() != "db-proxy" || w["shop-db-keeper"].GetService() != "db-keeper-1" || !w["shop-db-keeper"].GetDiscardVolumes() {
		t.Fatalf("beside it: %v", w)
	}
	g.settle()
	g.stage(state.FailoverSwitching)
	prepared := slices.IndexFunc(g.orders, func(o string) bool { return strings.HasPrefix(o, "n1 shop-db ") && strings.Contains(o, "psql -X -q") })
	if ready := slices.IndexFunc(g.orders, func(o string) bool { return strings.HasPrefix(o, "n1 shop-db-keeper ") }); ready < 0 || prepared < ready {
		t.Fatalf("orders %q", g.orders)
	}
	// It starts as a copy, and the proxies take its name over.
	w = g.workloads("n1")
	if db := w["shop-db"]; db.GetService() != "db-copy-1" || !db.GetCopy() || db.GetImage() != failover.Image("17", "trixie") || w["shop-db-proxy"].GetService() != "db" {
		t.Fatalf("switching: %v", w)
	}
	second := f.Copies[1].NodeID
	if g.workloads(second)["shop-db"] != nil {
		t.Fatal("the second copy came before the first runs")
	}
	if n := g.names("n4"); n["db"] != 0 || n["db-copy-1"] != 1 || n["db-keeper-2"] != 1 || g.workloads("n4")["shop-db-proxy"].GetService() != "db" {
		t.Fatalf("the app's server reaches %v", n)
	}
	g.leads("n1", "", 1)
	g.settle()
	g.stage(state.FailoverCopying)
	if db := g.workloads(second)["shop-db"]; db.GetService() != "db-copy-2" {
		t.Fatalf("second copy: %v", db)
	}
	if v, _ := g.cp.GetService(context.Background(), "shop", "", "db"); v.FailoverStatus.Protected {
		t.Fatal("protected before the copy is there")
	}
	g.leads("n1", second, 1)
	g.settle()
	g.stage(state.FailoverOn)
	v, err := g.cp.GetService(context.Background(), "shop", "", "db")
	if err != nil || !v.FailoverStatus.Protected || v.FailoverStatus.Copies[0].State != "main" || v.FailoverStatus.Copies[1].State != "in_step" ||
		v.FailoverStatus.Keepers[2].State != "ready" || !v.Status.Current {
		t.Fatalf("view %+v %+v %v", v.FailoverStatus, v.Status, err)
	}
}

func TestFailoverFollowsTheMainCopy(t *testing.T) {
	g := newCopyRig(t)
	g.turnOn()
	g.lose("n1")
	g.now = g.now.Add(time.Minute)
	g.leads("n2", "", 2)
	g.settle()
	if svc := g.db(); svc.NodeID != "n2" || svc.PinnedNode != "" || svc.Failover.SwitchedAt == nil {
		t.Fatalf("main copy on %s, pinned %q", svc.NodeID, svc.PinnedNode)
	}
	// The old one comes back and believes for a moment that nothing happened.
	g.back("n1")
	g.patroni["n1"] = &agentv1.DatabaseCopy{State: "running", Main: true, Timeline: 1}
	g.settle()
	if svc := g.db(); svc.NodeID != "n2" {
		t.Fatalf("main copy back on %s", svc.NodeID)
	}
	g.leads("n2", "n1", 2)
	g.settle()
	if v, _ := g.cp.GetService(context.Background(), "shop", "", "db"); !v.FailoverStatus.Protected {
		t.Fatalf("status %+v", v.FailoverStatus)
	}
}

func TestFailoverDeploysTheSecondCopyFirst(t *testing.T) {
	g := newCopyRig(t)
	g.turnOn()
	mem := int64(512 << 20)
	spec := g.db().Spec
	spec.MemoryBytes = mem
	if _, err := g.cp.PutService(context.Background(), "shop", "", spec, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if w := g.workloads("n1")["shop-db"]; !w.GetHold() {
		t.Fatal("the main copy does not wait")
	}
	if w := g.workloads("n2")["shop-db"]; w.GetHold() || w.GetMemoryBytes() != mem {
		t.Fatalf("second copy %v", w)
	}
	// The second starts again, which the main one has not noticed yet.
	g.patroni["n2"] = &agentv1.DatabaseCopy{State: "starting"}
	g.obey("n2")
	g.obey("n1")
	if w := g.workloads("n1")["shop-db"]; !w.GetHold() {
		t.Fatal("the main copy goes before the second is in step")
	}
	g.leads("n1", "n2", 1)
	g.obey("n2")
	if w := g.workloads("n1")["shop-db"]; w.GetHold() {
		t.Fatal("the main copy still waits")
	}
	// While it starts again the second takes over, and the deploy is done.
	g.leads("n2", "n1", 2)
	g.settle()
	if svc := g.db(); svc.NodeID != "n2" || svc.Deploy.Status != state.DeploySucceeded {
		t.Fatalf("on %s, deploy %+v", svc.NodeID, svc.Deploy)
	}
	// A second copy that is away holds nothing up.
	g.lose("n1")
	spec.MemoryBytes *= 2
	if _, err := g.cp.PutService(context.Background(), "shop", "", spec, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if w := g.workloads("n2")["shop-db"]; w.GetHold() {
		t.Fatal("the main copy waits for a server that is away")
	}
}

func TestFailoverOffAgain(t *testing.T) {
	g := newCopyRig(t)
	g.turnOn()
	if _, err := g.cp.RemoveFailover(context.Background(), "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	g.stage(state.FailoverLeaving)
	if g.workloads("n2")["shop-db"] != nil || g.workloads("n1")["shop-db"].GetService() != "db-copy-1" {
		t.Fatal("the second copy goes first")
	}
	if err := g.cp.sweepFailovers(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.stage(state.FailoverLeaving) // n2 has not said that it stopped it
	g.settle()
	g.stage(state.FailoverOff)
	w := g.workloads("n1")
	if db := w["shop-db"]; len(w) != 1 || db.GetService() != "db" || !strings.HasPrefix(db.GetImage(), "postgres:17") || len(db.GetEntrypoint()) == 0 {
		t.Fatalf("alone: %v", w)
	}
	if len(g.workloads("n2")) != 0 || len(g.workloads("n4")) != 1 || g.names("n4")["db"] != 1 {
		t.Fatalf("left over: %v", g.workloads("n4"))
	}
	// And on once more, with new numbers.
	if _, err := g.cp.SetFailover(context.Background(), "shop", "", "db", "", ""); err != nil {
		t.Fatal(err)
	}
	if f := g.db().Failover; f.Copies[0].N != 3 || f.Copies[1].N != 4 {
		t.Fatalf("copies %+v", f.Copies)
	}
}

func TestFailoverOffWithoutTheOtherServer(t *testing.T) {
	g := newCopyRig(t)
	g.turnOn()
	g.lose("n2")
	if _, err := g.cp.RemoveFailover(context.Background(), "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	g.settle()
	g.stage(state.FailoverLeaving)
	g.now = g.now.Add(copyGone)
	g.refuse = "pause"
	g.settle()
	g.stage(state.FailoverLeaving)
	g.refuse = ""
	g.settle()
	g.stage(state.FailoverOff)
}

func TestFailoverGivesUp(t *testing.T) {
	g := newCopyRig(t)
	if _, err := g.cp.SetFailover(context.Background(), "shop", "", "db", "", ""); err != nil {
		t.Fatal(err)
	}
	g.settle()
	g.stage(state.FailoverSwitching)
	g.now = g.now.Add(failoverSwitch + time.Second)
	g.settle()
	if f := g.stage(state.FailoverOff).Failover; !strings.Contains(f.Message, "did not come back within 10 minutes") {
		t.Fatalf("message %q", f.Message)
	}
	if db := g.workloads("n1")["shop-db"]; !strings.HasPrefix(db.GetImage(), "postgres:17") {
		t.Fatalf("database %v", db)
	}
}

func TestFailoverReplacesALostServer(t *testing.T) {
	g := newCopyRig(t)
	g.turnOn()
	if err := g.cp.RemoveNode(context.Background(), "n1", nil); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("removed the main copy's server: %v", err)
	}
	g.lose("n2")
	g.now = g.now.Add(time.Minute)
	g.leads("n1", "", 1)
	g.settle()
	if _, err := g.cp.ReplaceFailover(context.Background(), "shop", "", "db", "srv-1", ""); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("replaced the main copy's server: %v", err)
	}
	if _, err := g.cp.ReplaceFailover(context.Background(), "shop", "", "db", "srv-2", ""); err != nil {
		t.Fatal(err)
	}
	svc := g.stage(state.FailoverCopying)
	other := svc.Failover.Other("n1")
	if other.N != 3 || other.NodeID == "n2" || other.NodeID == "n3" {
		t.Fatalf("new copy %+v", other)
	}
	w := g.workloads(other.NodeID)
	if w["shop-db"].GetService() != "db-copy-3" || w["shop-db-keeper"].GetEnv()["KEEPER_JOIN"] != "1" ||
		w["shop-db-keeper"].GetVolumes()[0].GetName() != "shop-db-keeper-g2" {
		t.Fatalf("on the new server: %v", w)
	}
	g.leads("n1", other.NodeID, 1)
	g.settle()
	g.stage(state.FailoverOn)
	// A server that was removed is replaced without its name.
	g.lose("n3")
	if err := g.cp.RemoveNode(context.Background(), "n3", nil); err != nil {
		t.Fatal(err)
	}
	g.back("n2")
	if v, _ := g.cp.GetService(context.Background(), "shop", "", "db"); v.FailoverStatus.Keepers[2].State != "lost" {
		t.Fatalf("status %+v", v.FailoverStatus)
	}
	if _, err := g.cp.ReplaceFailover(context.Background(), "shop", "", "db", "", "srv-2"); err != nil {
		t.Fatal(err)
	}
	g.settle()
	if v, _ := g.cp.GetService(context.Background(), "shop", "", "db"); v.FailoverStatus.Keepers[2].State != "ready" || !v.FailoverStatus.Protected {
		t.Fatalf("status %+v", v.FailoverStatus)
	}
}

func TestFailoverMendsAndWarns(t *testing.T) {
	g := newCopyRig(t)
	g.turnOn()
	g.leads("n1", "n2", 1)
	g.patroni["n1"].Members[1].State, g.patroni["n1"].Members[1].Role = "running", "replica"
	g.patroni["n2"].State = "running"
	alerts := func() []state.Alert {
		t.Helper()
		book, err := g.cp.ruleBook(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		out, err := g.cp.conditions(context.Background(), g.now, book, nil)
		if err != nil {
			t.Fatal(err)
		}
		var mine []state.Alert
		for _, a := range out {
			if a.Rule == RuleNoSecondCopy {
				mine = append(mine, a)
			}
		}
		return mine
	}
	g.settle()
	if a := alerts(); len(a) != 0 {
		t.Fatalf("too soon: %v", a)
	}
	g.now = g.now.Add(copyStuck + time.Second)
	g.settle()
	again := func() int {
		n := 0
		for _, o := range g.orders {
			if strings.Contains(o, "reinit") {
				n++
			}
		}
		return n
	}
	if again() != 1 || !strings.Contains(g.orders[len(g.orders)-1], "shop-db db-copy-2") {
		t.Fatalf("orders %q", g.orders)
	}
	if a := alerts(); len(a) != 1 || a[0].Service != "db" || !strings.Contains(a[0].Message, "not in step") {
		t.Fatalf("alerts %v", a)
	}
	g.leads("n1", "n2", 1)
	g.settle()
	if a := alerts(); len(a) != 0 {
		t.Fatalf("still: %v", a)
	}
}

func TestFailoverRefusals(t *testing.T) {
	g := newCopyRig(t)
	ctx := context.Background()
	refused := func(what string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
	}
	_, err := g.cp.SetFailover(ctx, "shop", "", "web", "", "")
	refused("an app", err, "not a Postgres database")
	_, err = g.cp.SetFailover(ctx, "shop", "", "db", "srv-1", "")
	refused("the same server", err, "a server of their own")
	g.lose("n5")
	_, err = g.cp.SetFailover(ctx, "shop", "", "db", "srv-5", "")
	refused("a server that is away", err, "not connected")
	g.cp.hub.runsCopies("n2", false)
	_, err = g.cp.SetFailover(ctx, "shop", "", "db", "srv-2", "")
	refused("an old agent", err, "too old")
	g.lose("n4")
	_, err = g.cp.SetFailover(ctx, "shop", "", "db", "", "")
	refused("two servers", err, "needs three servers")
	g.back("n2")
	if _, err := g.cp.PutService(ctx, "shop", "", workload.Spec{Name: "db-copy-1", Image: "nginx"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err = g.cp.SetFailover(ctx, "shop", "", "db", "", "")
	refused("a name that is taken", err, "db-copy-1")
	if err := g.cp.DeleteService(ctx, "shop", "", "db-copy-1"); err != nil {
		t.Fatal(err)
	}
	g.settle()
	g.turnOn()
	_, err = g.cp.SetFailover(ctx, "shop", "", "db", "", "")
	refused("twice", err, "already")
	_, err = g.cp.SetPublicAccess(ctx, "shop", "", "db", true, nil)
	refused("a public port", err, "second copy")
	_, err = g.cp.SetPITR(ctx, "shop", "", "db", &state.PITRSettings{Keep: 3})
	refused("point-in-time recovery", err, "second copy")
	_, err = g.cp.MoveService(ctx, "shop", "", "db", "srv-3", false)
	refused("a move", err, "second copy")
	spec := g.db().Spec
	spec.Command = []string{"sh", "-c", "postgres"}
	_, err = g.cp.PutService(ctx, "shop", "", spec, state.ServiceOptions{})
	refused("a command of its own", err, "second copy")
	if _, err := g.cp.SwitchFailover(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	if last := g.orders[len(g.orders)-1]; !strings.HasPrefix(last, "n1 shop-db ") || !strings.HasSuffix(last, " db-copy-1 db-copy-2") {
		t.Fatalf("order %q", last)
	}
}
