package controlplane

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// moveRig has shop/files, with a volume and a domain, running on n1, and an
// empty server n2.
type moveRig struct {
	t    *testing.T
	cp   *ControlPlane
	now  time.Time
	subs map[string]*subscription
}

func newMoveRig(t *testing.T) *moveRig {
	t.Helper()
	g := &moveRig{t: t, now: time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC), subs: map[string]*subscription{}}
	g.cp = newControlPlane(t, func() time.Time { return g.now })
	ctx := context.Background()
	if err := g.cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: g.now,
		ExpiresAt: g.now.Add(time.Hour), UsesLeft: 2}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"n1", "n2"} {
		if _, err := g.cp.store.EnrollNode(ctx, "tok", "s", g.now, state.Node{ID: id, Hostname: "srv-" + id[1:], EnrolledAt: g.now.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		if _, err := g.cp.store.SetNodeMesh(ctx, id, "key-"+id, id+".example.com:51820", 64); err != nil {
			t.Fatal(err)
		}
		g.subs[id] = g.cp.hub.subscribe(id, g.now, true, true, true, true, true, true, true, true, true, true)
	}
	if _, err := g.cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cp.PutService(ctx, "shop", "", workload.Spec{Name: "files", Image: "nginx", Volumes: []workload.Volume{{Name: "data", Path: "/data"}}},
		state.ServiceOptions{PinnedNode: "n1", Domains: []state.Domain{{Host: "files.example.com", Port: 80}}}); err != nil {
		t.Fatal(err)
	}
	g.runs("n1")
	return g
}

func (g *moveRig) svc() state.Service {
	g.t.Helper()
	svc, err := g.cp.store.GetService(context.Background(), "shop", "", "files")
	if err != nil {
		g.t.Fatal(err)
	}
	return svc
}

func (g *moveRig) doc(node string) *agentv1.DesiredState {
	g.t.Helper()
	ctx := context.Background()
	n, services, err := g.cp.store.NodeServices(ctx, node)
	if err != nil {
		g.t.Fatal(err)
	}
	doc, services := g.cp.placedState(ctx, n, services, nil, nil)
	passing, err := g.cp.moveState(ctx, doc, services)
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.cp.meshState(ctx, doc, services, passing); err != nil {
		g.t.Fatal(err)
	}
	return doc
}

func (g *moveRig) report(node string, req *agentv1.ReportStatusRequest) {
	g.t.Helper()
	if _, err := (&agentService{cp: g.cp}).ReportStatus(context.WithValue(context.Background(), nodeIDKey{}, node), req); err != nil {
		g.t.Fatal(err)
	}
}

func (g *moveRig) runs(node string) {
	g.t.Helper()
	w := g.svc().Workload()
	g.report(node, &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: w.Name, ContainerId: "c", SpecHash: w.Hash(),
		State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, Address: "10.99.1.5"}}})
}

// says has a node report on the part in a move its desired state gives it.
func (g *moveRig) says(node string, st *agentv1.MoveStatus) {
	g.t.Helper()
	moves := g.doc(node).GetMoves()
	if len(moves) != 1 {
		g.t.Fatalf("%s has moves %v", node, moves)
	}
	st.Workload, st.Number, st.Id, st.Step = moves[0].GetWorkload(), moves[0].GetNumber(), moves[0].GetId(), moves[0].GetStep()
	g.report(node, &agentv1.ReportStatusRequest{Moves: []*agentv1.MoveStatus{st}})
}

// copied has both servers report the end of the copy.
func (g *moveRig) copied() {
	g.t.Helper()
	g.says("n2", done())
	g.status(state.MoveCopying) // n1 has not said yet that it has stopped it
	g.says("n1", done())
	g.status(state.MoveStarting)
}

// returned checks that the service waits on n1 until n2 has let go of it.
func (g *moveRig) returned() {
	g.t.Helper()
	g.status(state.MoveReturning)
	if d := g.doc("n1"); len(d.GetWorkloads()) != 1 || !strings.Contains(d.GetWorkloads()[0].GetStopped(), "srv-2") || d.GetRoutes()[0].GetMaintenance() == nil {
		g.t.Fatalf("old server before the new one let go: %v", d)
	}
	d := g.doc("n2")
	if len(d.GetWorkloads()) != 0 || d.GetMoves()[0].GetStep() != agentv1.MoveStep_MOVE_STEP_RELEASE {
		g.t.Fatalf("new server that has to let go: %v", d)
	}
	g.says("n2", done())
}

func (g *moveRig) start() {
	g.t.Helper()
	if _, err := g.cp.MoveService(context.Background(), "shop", "", "files", "srv-2", false); err != nil {
		g.t.Fatal(err)
	}
}

func (g *moveRig) status(want state.MoveStatus) state.Move {
	g.t.Helper()
	moves := g.svc().Moves
	if len(moves) == 0 || moves[len(moves)-1].Status != want {
		g.t.Fatalf("moves %+v, want %s", moves, want)
	}
	return moves[len(moves)-1]
}

var doneCopy = agentv1.MoveStatus{State: agentv1.MoveState_MOVE_STATE_DONE, Bytes: 2048, TotalBytes: 2048, Files: 3}

func done() *agentv1.MoveStatus {
	return &agentv1.MoveStatus{State: doneCopy.State, Bytes: doneCopy.Bytes, TotalBytes: doneCopy.TotalBytes, Files: doneCopy.Files}
}

func TestMoveService(t *testing.T) {
	g := newMoveRig(t)
	ctx := context.Background()
	g.start()
	if d := g.doc("n1"); d.GetMoves()[0].GetStep() != agentv1.MoveStep_MOVE_STEP_MEASURE || d.GetWorkloads()[0].GetStopped() != "" {
		t.Fatalf("old server while preparing: %v", d)
	}
	mv := g.doc("n2").GetMoves()[0]
	if mv.GetStep() != agentv1.MoveStep_MOVE_STEP_PREPARE || mv.GetPeer() != "n1" || !strings.HasSuffix(mv.GetAddress(), ":5444") ||
		mv.GetImage() != "nginx" || len(mv.GetVolumes()) != 1 || mv.GetVolumes()[0].GetVolume() != workload.DockerVolumeName("shop-data") {
		t.Fatalf("new server while preparing: %v", mv)
	}
	g.says("n2", done())
	g.status(state.MoveCopying)

	// The app is stopped, its domain has a page, and nobody is alarmed.
	d := g.doc("n1")
	if d.GetMoves()[0].GetStep() != agentv1.MoveStep_MOVE_STEP_SEND || !strings.Contains(d.GetWorkloads()[0].GetStopped(), "srv-2") || d.GetRoutes()[0].GetMaintenance() == nil {
		t.Fatalf("old server while copying: %v", d)
	}
	if len(g.doc("n2").GetWorkloads()) != 0 {
		t.Fatal("the new server runs it before its files are there")
	}
	if planned, err := g.cp.plannedDowntime(ctx); err != nil || !planned[RuleServiceDown+"|"+g.svc().ID] {
		t.Fatalf("an outage alert would fire: %v %v", planned, err)
	}
	g.says("n2", &agentv1.MoveStatus{State: agentv1.MoveState_MOVE_STATE_RUNNING, Bytes: 1024, TotalBytes: 2048})
	if m := g.status(state.MoveCopying); m.Bytes != 1024 || m.TotalBytes != 2048 {
		t.Fatalf("progress %+v", m)
	}
	g.now = g.now.Add(time.Minute)
	g.copied()
	if d := g.doc("n1"); len(d.GetWorkloads()) != 0 || len(d.GetRoutes()) != 1 || d.GetRoutes()[0].GetMaintenance() == nil {
		t.Fatalf("old server while starting: %v", d)
	}

	g.doc("n2") // it joins the environment's network, and runs the app
	g.now = g.now.Add(time.Minute)
	g.runs("n2")
	if m := g.status(state.MoveSucceeded); m.Cleanup != state.CopyKept || m.FinishedAt.Sub(*m.StoppedAt) != 2*time.Minute {
		t.Fatalf("move %+v", m)
	}
	// The old server passes visitors on, and both can answer for the
	// domain's certificate.
	r := g.doc("n1").GetRoutes()[0]
	if r.GetMaintenance() != nil || len(r.GetRemoteUpstreams()) != 1 || r.GetRemoteUpstreams()[0] != "10.99.1.5:80" || len(r.GetAcmePeers()) != 1 {
		t.Fatalf("old server's route: %v", r)
	}
	if r := g.doc("n2").GetRoutes()[0]; r.GetMaintenance() != nil || len(r.GetRemoteUpstreams()) != 0 || len(r.GetAcmePeers()) != 1 {
		t.Fatalf("new server's route: %v", r)
	}

	// A domain that still points at the old server holds up the clean-up.
	if _, err := g.cp.store.(*state.PostgresStore).Pool().Exec(ctx, `UPDATE nodes SET mesh_endpoint = CASE id WHEN 'n1' THEN '198.51.100.1:51820' ELSE '198.51.100.2:51820' END`); err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]string{"198.51.100.1": PointsOld, "198.51.100.2": PointsNew, "192.0.2.1": PointsOther, "": PointsNowhere} {
		g.cp.lookupHost = func(context.Context, string) ([]netip.Addr, error) {
			if ip == "" {
				return nil, &net.DNSError{IsNotFound: true}
			}
			return []netip.Addr{netip.MustParseAddr(ip)}, nil
		}
		dns, err := g.cp.MoveDNS(ctx, "shop", "", "files")
		if err != nil || dns.Address != "198.51.100.2" || len(dns.Hosts) != 1 || dns.Hosts[0].Points != want {
			t.Fatalf("a domain at %q: %+v, %v", ip, dns, err)
		}
	}
	g.cp.lookupHost = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.51.100.1")}, nil
	}
	if _, err := g.cp.CleanUpMoves(ctx, "shop", "", "files", false, nil); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("cleaned up under visitors: %v", err)
	}
	if _, err := g.cp.CleanUpMoves(ctx, "shop", "", "files", true, nil); err != nil {
		t.Fatal(err)
	}
	d = g.doc("n1")
	if len(d.GetRoutes()) != 0 || d.GetMoves()[0].GetStep() != agentv1.MoveStep_MOVE_STEP_CLEANUP || d.GetMoves()[0].GetOnlyMoved() {
		t.Fatalf("old server while cleaning up: %v", d)
	}
	g.says("n1", done())
	if d := g.doc("n1"); len(d.GetMoves()) != 0 || g.svc().Moves[0].Cleanup != "" {
		t.Fatalf("still cleaning up: %v", d)
	}
}

// Whatever goes wrong, the service runs again where it was, and what the
// move copied is deleted.
func TestMoveGoesBack(t *testing.T) {
	failed := func(msg string) *agentv1.MoveStatus {
		return &agentv1.MoveStatus{State: agentv1.MoveState_MOVE_STATE_FAILED, Message: msg}
	}
	toCopying := func(g *moveRig) { g.says("n2", done()); g.status(state.MoveCopying) }
	toStarting := func(g *moveRig) { toCopying(g); g.copied() }
	for name, c := range map[string]struct {
		fail    func(g *moveRig)
		message string
		cleanup string
	}{
		"not ready":      {func(g *moveRig) { g.says("n2", failed("disk full")) }, "disk full", ""},
		"cannot be read": {func(g *moveRig) { g.says("n1", failed("no such volume")) }, "no such volume", ""},
		"never ready":    {func(g *moveRig) { g.now = g.now.Add(movePrepare + time.Second); g.cp.sweepMoves(context.Background()) }, "not ready after 30 minutes", ""},
		"copy fails":     {func(g *moveRig) { toCopying(g); g.says("n2", failed("damaged")) }, "damaged", state.CopyDeleting},
		"new server gone": {func(g *moveRig) {
			toCopying(g)
			g.cp.hub.unsubscribe(g.subs["n2"], g.now)
			g.now = g.now.Add(moveOffline - time.Second)
			g.cp.sweepMoves(context.Background())
			g.status(state.MoveCopying)
			g.now = g.now.Add(2 * time.Second)
			g.cp.sweepMoves(context.Background())
		}, "srv-2 was not connected", state.CopyDeleting},
		"will not start": {func(g *moveRig) {
			toStarting(g)
			w := g.svc().Workload()
			g.report("n2", &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: w.Name, State: agentv1.WorkloadState_WORKLOAD_STATE_FAILED,
				FailedSpecHash: w.Hash(), FailedDeploy: uint64(g.svc().Deploy.Number), FailedMessage: "exit 1"}}})
			g.returned()
		}, "did not start on srv-2: exit 1", state.CopyKept},
		"never starts": {func(g *moveRig) {
			toStarting(g)
			g.now = g.now.Add(moveStart + time.Second)
			g.cp.sweepMoves(context.Background())
			g.returned()
		}, "not running on srv-2", state.CopyKept},
		"new server off for good": {func(g *moveRig) {
			toStarting(g)
			take := func() error { _, err := g.cp.CancelMove(context.Background(), "shop", "", "files", true); return err }
			if err := take(); err == nil || !strings.Contains(err.Error(), "srv-2 is connected") {
				g.t.Fatalf("taken back from a server that may run it: %v", err)
			}
			g.cp.hub.unsubscribe(g.subs["n2"], g.now)
			if err := take(); err == nil || !strings.Contains(err.Error(), "may come back") {
				g.t.Fatalf("taken back from a server that was away for a moment: %v", err)
			}
			g.now = g.now.Add(moveOffline)
			if err := take(); err != nil {
				g.t.Fatal(err)
			}
		}, "while srv-2 was off", state.CopyKept},
	} {
		t.Run(name, func(t *testing.T) {
			g := newMoveRig(t)
			g.start()
			c.fail(g)
			m := g.status(state.MoveFailed)
			if !strings.Contains(m.Message, c.message) || m.Cleanup != c.cleanup {
				t.Fatalf("move %+v, want %q and clean-up %q", m, c.message, c.cleanup)
			}
			svc := g.svc()
			if svc.NodeID != "n1" || svc.Deploy.Status != state.DeploySucceeded {
				t.Fatalf("on %s, deploy %s", svc.NodeID, svc.Deploy.Status)
			}
			d := g.doc("n1")
			if len(d.GetMoves()) != 0 || d.GetWorkloads()[0].GetStopped() != "" || d.GetRoutes()[0].GetMaintenance() != nil {
				t.Fatalf("old server: %v", d)
			}
			d = g.doc("n2")
			if len(d.GetWorkloads()) != 0 || (len(d.GetMoves()) == 1) != (c.cleanup == state.CopyDeleting) {
				t.Fatalf("new server: %v", d)
			}
			for _, mv := range d.GetMoves() {
				if mv.GetStep() != agentv1.MoveStep_MOVE_STEP_CLEANUP || !mv.GetOnlyMoved() {
					t.Fatalf("clean-up %v", mv)
				}
			}
		})
	}
}

// Once told to start on the new server, the service may be running there
// even if dokd cannot see it: it is not taken back.
func TestMoveWaitsForServerThatMayServe(t *testing.T) {
	g := newMoveRig(t)
	g.start()
	g.says("n2", done())
	g.copied()
	g.cp.hub.unsubscribe(g.subs["n2"], g.now)
	g.now = g.now.Add(24 * time.Hour)
	g.cp.sweepMoves(context.Background())
	g.status(state.MoveStarting)
	if _, err := g.cp.CancelMove(context.Background(), "shop", "", "files", false); err == nil {
		t.Fatal("canceled while it may be running on the new server")
	}

	// Back again, that server has yet to say how the service is, and then
	// has the whole time to start it.
	g.cp.hub.subscribe("n2", g.now, true, true, true, true, true, true, true, true, true, true)
	g.cp.sweepMoves(context.Background())
	g.status(state.MoveStarting)
	g.now = g.now.Add(moveStart + time.Second)
	g.cp.sweepMoves(context.Background())
	g.status(state.MoveStarting)
	g.runs("n2")
	g.status(state.MoveSucceeded)
}

// Force answers every reason not to clean up, so all of them are said. And a
// service can start on the copy again instead.
func TestOnlyCopy(t *testing.T) {
	g := newMoveRig(t)
	ctx := context.Background()
	g.start()
	g.says("n2", done())
	g.copied()
	g.runs("n2")
	pool := g.cp.store.(*state.PostgresStore).Pool()
	if _, err := pool.Exec(ctx, `UPDATE nodes SET mesh_endpoint = CASE id WHEN 'n1' THEN '198.51.100.1:51820' ELSE '198.51.100.2:51820' END`); err != nil {
		t.Fatal(err)
	}
	g.cp.lookupHost = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.51.100.1")}, nil
	}
	refused := func(want ...string) {
		t.Helper()
		_, err := g.cp.CleanUpMoves(ctx, "shop", "", "files", false, nil)
		for _, w := range want {
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Fatalf("clean up: %v, want %q", err, w)
			}
		}
		// The dashboard shows the same, and only then forces it.
		dns, err := g.cp.MoveDNS(ctx, "shop", "", "files")
		if all := strings.Join(dns.Keep, "\n"); err != nil || len(dns.Keep) != len(want) {
			t.Fatalf("reasons %q, %v", all, err)
		}
	}
	g.cp.hub.unsubscribe(g.subs["n2"], g.now)
	refused("srv-2, which has the files files uses, is not connected", "the DNS of files.example.com still points")
	// Force that was given for one of them does not answer the other.
	dns, err := g.cp.MoveDNS(ctx, "shop", "", "files")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.cp.CleanUpMoves(ctx, "shop", "", "files", true, dns.Keep[1:]); err == nil || !strings.Contains(err.Error(), "is not connected") || strings.Contains(err.Error(), "the DNS of") {
		t.Fatalf("a reason nobody saw: %v", err)
	}
	g.subs["n2"] = g.cp.hub.subscribe("n2", g.now, true, true, true, true, true, true, true, true, true, true)
	if _, err := pool.Exec(ctx, `UPDATE service_moves SET stray = true`); err != nil {
		t.Fatal(err)
	}
	refused("may be the only one", "files.example.com still points")

	if _, err := g.cp.MoveService(ctx, "shop", "", "files", "srv-1", true); err != nil {
		t.Fatal(err)
	}
	if mv := g.doc("n1").GetMoves()[0]; !mv.GetUseCopy() || len(mv.GetReplace()) != 0 || len(mv.GetVolumes()) != 1 {
		t.Fatalf("told to %v", mv)
	}
}

// A newer version that fails on the new server is the deploy's trouble: the
// one before it runs there, with visitors and new data.
func TestMoveArrivesInAnyVersion(t *testing.T) {
	g := newMoveRig(t)
	g.start()
	g.says("n2", done())
	g.copied()
	w := g.svc().Workload()
	g.report("n2", &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: w.Name, SpecHash: "older", ContainerId: "c",
		State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, FailedSpecHash: w.Hash(), FailedDeploy: uint64(g.svc().Deploy.Number), FailedMessage: "exit 1"}}})
	if g.status(state.MoveSucceeded); g.svc().NodeID != "n2" {
		t.Fatal("taken back although it runs there")
	}
}

// A report on a move with the same number from before a restore says nothing
// about this one.
func TestMoveIgnoresReportsOnAnother(t *testing.T) {
	g := newMoveRig(t)
	g.start()
	mv := g.doc("n2").GetMoves()[0]
	st := done()
	st.Workload, st.Number, st.Step, st.Id = mv.GetWorkload(), mv.GetNumber(), mv.GetStep(), "mov_before"
	g.report("n2", &agentv1.ReportStatusRequest{Moves: []*agentv1.MoveStatus{st}})
	g.status(state.MovePreparing)
}

// The document that has the service is read before the one that has the move:
// a move that goes on in between never leaves the service running.
func TestStoppedFromTheSameRead(t *testing.T) {
	g := newMoveRig(t)
	ctx := context.Background()
	g.start()
	g.says("n2", done())
	n, services, err := g.cp.store.NodeServices(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	g.copied()
	doc, services := g.cp.placedState(ctx, n, services, nil, nil)
	if _, err := g.cp.moveState(ctx, doc, services); err != nil {
		t.Fatal(err)
	}
	if doc.GetWorkloads()[0].GetStopped() == "" {
		t.Fatal("the old server starts the service again")
	}
}

func TestMoveRefusals(t *testing.T) {
	g := newMoveRig(t)
	ctx := context.Background()
	refused := func(to, want string) {
		t.Helper()
		if _, err := g.cp.MoveService(ctx, "shop", "", "files", to, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("move to %s: %v, want %q", to, err, want)
		}
	}
	refused("srv-9", "srv-9")
	refused("srv-1", "already")
	g.cp.hub.unsubscribe(g.subs["n2"], g.now)
	refused("srv-2", "not connected")
	g.cp.hub.subscribe("n2", g.now, true, true, true, true, true, false, true, true, true, true)
	refused("srv-2", "too old to move")
}
