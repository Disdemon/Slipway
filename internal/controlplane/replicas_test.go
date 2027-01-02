package controlplane

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestReplicaFlow runs a service with three replicas on three nodes:
// routes to all of them, deploys one replica at a time, a failed deploy
// rolled back, and a replica moved off a server that went offline.
func TestReplicaFlow(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	store := cp.store
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 3}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"n1", "n2", "n3"} {
		if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: id, EnrolledAt: now.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	subs := map[string]*subscription{}
	for _, id := range []string{"n1", "n2", "n3"} {
		subs[id] = cp.hub.subscribe(id, now, true, true, true, true, true, true, true, true, true, true)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "web.example.com"}}}); err != nil {
		t.Fatal(err)
	}
	view, err := cp.ScaleService(ctx, "shop", "", "web", 3)
	if err != nil || len(view.ReplicaStatus) != 3 {
		t.Fatalf("scale: %+v %v", view, err)
	}
	if _, err := cp.ScaleService(ctx, "shop", "", "web", 0); err == nil {
		t.Fatal("scaled to 0")
	}

	get := func() state.Service {
		t.Helper()
		svc, err := store.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	desired := func(node string) *agentv1.DesiredState {
		t.Helper()
		n, services, err := store.NodeServices(ctx, node)
		if err != nil {
			t.Fatal(err)
		}
		doc := desiredState(n, services, nil, nil, "")
		cp.replicaState(doc, services)
		return doc
	}
	agent := &agentService{cp: cp}
	// report has every replica on a node report running the current spec,
	// or the replicas given by ordinal report a failure.
	report := func(node string, ordinals map[int]string) {
		t.Helper()
		svc := get()
		req := &agentv1.ReportStatusRequest{}
		for _, p := range svc.Placements() {
			if p.NodeID != node {
				continue
			}
			w := svc.AsReplica(p.Ordinal, p.NodeID).Workload()
			st := &agentv1.WorkloadStatus{Name: w.Name, State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING,
				SpecHash: w.Hash(), Address: "10.240.0." + string(rune('0'+p.Ordinal))}
			if failure, ok := ordinals[p.Ordinal]; ok {
				st.SpecHash = "old"
				st.FailedSpecHash, st.FailedDeploy, st.FailedMessage = w.Hash(), uint64(svc.Deploy.Number), failure
			}
			req.Workloads = append(req.Workloads, st)
		}
		if _, err := agent.ReportStatus(context.WithValue(ctx, nodeIDKey{}, node), req); err != nil {
			t.Fatal(err)
		}
	}
	nodeOf := map[int]string{}
	for _, p := range get().Placements() {
		nodeOf[p.Ordinal] = p.NodeID
	}
	if nodes := []string{nodeOf[1], nodeOf[2], nodeOf[3]}; slices.Contains(nodes, "") || nodes[0] == nodes[1] || nodes[1] == nodes[2] || nodes[0] == nodes[2] {
		t.Fatalf("replicas on %v", nodes)
	}
	hold := func(ordinal int) bool {
		t.Helper()
		name := get().AsReplica(ordinal, nodeOf[ordinal]).WorkloadName()
		for _, w := range desired(nodeOf[ordinal]).GetWorkloads() {
			if w.GetName() == name {
				return w.GetHold()
			}
		}
		t.Fatalf("%s is not in %s's desired state", name, nodeOf[ordinal])
		return false
	}

	// The first deploy: every replica reports, and it succeeds.
	for _, n := range []string{"n1", "n2", "n3"} {
		report(n, nil)
	}
	if svc := get(); svc.Deploy.Status != state.DeploySucceeded {
		t.Fatalf("first deploy %+v", svc.Deploy)
	}
	route := desired(nodeOf[1]).GetRoutes()[0]
	if got := route.GetRemoteUpstreams(); !slices.Equal(got, []string{"10.240.0.2:80", "10.240.0.3:80"}) {
		t.Errorf("remote upstreams %v", got)
	}
	if hold(2) || hold(3) {
		t.Error("held with no deploy going on")
	}

	// A new spec rolls out one replica at a time.
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx:2"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "web.example.com"}}}); err != nil {
		t.Fatal(err)
	}
	if hold(1) || !hold(2) || !hold(3) {
		t.Fatalf("holds %v %v %v, want only 2 and 3", hold(1), hold(2), hold(3))
	}
	report(nodeOf[1], nil)
	if hold(2) || !hold(3) {
		t.Fatalf("after replica 1: holds %v %v", hold(2), hold(3))
	}
	if svc := get(); svc.Deploy.Status != state.DeployPending {
		t.Fatalf("settled early: %+v", svc.Deploy)
	}
	report(nodeOf[2], nil)
	if hold(3) {
		t.Fatal("replica 3 still held")
	}
	report(nodeOf[3], nil)
	if svc := get(); svc.Deploy.Status != state.DeploySucceeded || svc.Deploy.Number != 2 {
		t.Fatalf("second deploy %+v", svc.Deploy)
	}

	// One replica fails the next deploy: it fails and rolls back.
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx:3"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "web.example.com"}}}); err != nil {
		t.Fatal(err)
	}
	report(nodeOf[1], map[int]string{1: "health check failed"})
	if svc := get(); svc.Deploy.Number != 4 || svc.Deploy.RollbackOf != 2 || svc.Spec.Image != "nginx:2" {
		t.Fatalf("after a failed replica: %+v %s", svc.Deploy, svc.Spec.Image)
	}

	// A server goes offline: after ReplicaFailover its replica moves.
	cp.hub.unsubscribe(subs[nodeOf[3]], now)
	cp.sweepReplicas(ctx)
	if got := get().Placements()[2].NodeID; got != nodeOf[3] {
		t.Fatalf("moved after no time: %s", got)
	}
	now = now.Add(ReplicaFailover + time.Second)
	cp.sweepReplicas(ctx)
	moved := get().Placements()[2].NodeID
	if moved == nodeOf[3] || moved == "" {
		t.Fatalf("replica 3 still on %q", moved)
	}
	if v, err := cp.GetService(ctx, "shop", "", "web"); err != nil || !strings.HasPrefix(v.ReplicaStatus[2].Workload, "shop-web-r3") {
		t.Errorf("view %+v %v", v.ReplicaStatus, err)
	}
}
