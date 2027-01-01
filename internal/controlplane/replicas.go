package controlplane

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strconv"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// Replicas: copies of a stateless service on several servers. Every server
// that runs one serves the service's domains and balances requests across
// all of them over the mesh; a deploy reaches them one at a time; and the
// replicas of a server offline for ReplicaFailover start elsewhere. See
// docs/adr/0034-replicas.md.

const (
	// ReplicaInterval is how often dokd checks where replicas run.
	ReplicaInterval = 15 * time.Second
	// ReplicaFailover is how long a server is offline before its replicas
	// start on other servers.
	ReplicaFailover = 2 * time.Minute
)

// ReplicaStatus is one replica of a service and what its node last
// reported about it.
type ReplicaStatus struct {
	Ordinal  int    `json:"ordinal"`
	NodeID   string `json:"node_id,omitempty"`
	Workload string `json:"workload"`
	// Leaving is true for one that gets no more visitors and goes soon.
	Leaving bool `json:"leaving,omitempty"`
	// Status is nil while the replica is unplaced or not reported yet.
	Status *WorkloadStatus `json:"status,omitempty"`
}

// ScaleService sets how many replicas a service runs.
func (cp *ControlPlane) ScaleService(ctx context.Context, project, env, name string, replicas int) (ServiceView, error) {
	svc, change, err := cp.store.ScaleService(ctx, project, env, name, replicas, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("service scaled", "service", svc.Label(), "replicas", svc.Replicas, "nodes", nodesOfReplicas(svc))
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

func nodesOfReplicas(svc state.Service) []string {
	var out []string
	for _, r := range svc.Placements() {
		out = append(out, r.NodeID)
	}
	return out
}

// replicaStatuses lists a replicated service's replicas with their status.
func (cp *ControlPlane) replicaStatuses(svc state.Service) []ReplicaStatus {
	var out []ReplicaStatus
	for _, r := range svc.Placements() {
		rs := ReplicaStatus{Ordinal: r.Ordinal, NodeID: r.NodeID, Leaving: svc.Leaving(r.Ordinal)}
		rep := svc.AsReplica(r.Ordinal, r.NodeID)
		w := rep.Workload()
		rs.Workload = w.Name
		if r.NodeID != "" {
			if st, ok := cp.reports.workloads(r.NodeID)[w.Name]; ok {
				rs.Status = cp.workloadStatus(svc, st, w.Hash())
			}
		}
		out = append(out, rs)
	}
	return out
}

// replicaState fills in a node's desired state for the replicated services
// on it: the replicas on other nodes its proxy also sends their domains'
// requests to, and which of its replicas wait their turn in a deploy.
func (cp *ControlPlane) replicaState(doc *agentv1.DesiredState, services []state.Service) {
	byWorkload := map[string]state.Service{}
	for _, svc := range services {
		if svc.Replicas > 1 {
			byWorkload[svc.WorkloadName()] = svc
		}
	}
	if len(byWorkload) == 0 {
		return
	}
	for _, w := range doc.Workloads {
		if svc, ok := byWorkload[w.GetName()]; ok {
			w.Hold = cp.holdReplica(svc)
		}
	}
	for _, r := range doc.Routes {
		svc, ok := byWorkload[r.GetWorkload()]
		if !ok {
			continue
		}
		port := strconv.FormatUint(uint64(r.GetPort()), 10)
		for _, p := range svc.Placements() {
			if p.NodeID == "" || p.NodeID == doc.GetNodeId() || svc.Leaving(p.Ordinal) {
				continue
			}
			name := svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName()
			if a := cp.reports.address(p.NodeID, name); a != "" {
				r.RemoteUpstreams = append(r.RemoteUpstreams, net.JoinHostPort(a, port))
			}
		}
	}
}

// holdReplica reports whether a replica waits for the replicas before it to
// run the service's pending deploy. Replicas on servers that are not
// connected do not hold up the others.
func (cp *ControlPlane) holdReplica(svc state.Service) bool {
	if svc.Deploy.Status != state.DeployPending {
		return false
	}
	me := max(svc.Replica, 1)
	for _, p := range svc.Placements() {
		if p.Ordinal >= me {
			break
		}
		if p.NodeID == "" || !cp.connected(p.NodeID) {
			continue
		}
		if !cp.replicaCurrent(svc, p) {
			return true
		}
	}
	return false
}

func (cp *ControlPlane) connected(nodeID string) bool {
	ok, _ := cp.hub.status(nodeID)
	return ok
}

// replicaCurrent reports whether a replica runs the service's spec.
func (cp *ControlPlane) replicaCurrent(svc state.Service, p state.ReplicaNode) bool {
	w := svc.AsReplica(p.Ordinal, p.NodeID).Workload()
	st := cp.reports.workloads(p.NodeID)[w.Name]
	return st.GetSpecHash() == w.Hash() && up(st)
}

// deployOutcome works out a pending deploy from what every replica's node
// reported: it fails as soon as one replica fails it, and succeeds once
// every replica on a connected node runs it. done is false while it goes on.
func (cp *ControlPlane) deployOutcome(svc state.Service) (status state.DeployStatus, message string, done bool) {
	// A redeploy of the same spec is already running: it succeeds only once
	// its pre-deploy command has, and what it waits for.
	if svc.NeedsPreDeploy() || svc.WaitingFor() != "" {
		return "", "", false
	}
	if message, failed := cp.secondFailed(svc); failed {
		return state.DeployFailed, message, true
	}
	running := 0
	for _, p := range svc.Placements() {
		if p.NodeID == "" {
			continue
		}
		w := svc.AsReplica(p.Ordinal, p.NodeID).Workload()
		st, reported := cp.reports.workloads(p.NodeID)[w.Name]
		hash := w.Hash()
		switch {
		case reported && st.GetFailedSpecHash() == hash && st.GetFailedDeploy() == uint64(svc.Deploy.Number):
			return state.DeployFailed, st.GetFailedMessage(), true
		case reported && svc.Spec.Once == nil && st.GetSpecHash() == hash && keepsCrashing(st) &&
			st.GetTrouble().GetExitedAt() >= svc.Deploy.MadeAt.Unix():
			// It passed its check, so the agent counts the deploy as done, but
			// the replicas after it would wait for it for ever. A crash from
			// before the deploy says nothing of it: going back to a version
			// that was paused for crashing tries it once more.
			return state.DeployFailed, crashedMessage(svc, p.Ordinal, st.GetTrouble()), true
		case svc.Spec.Once != nil:
			if st.GetFinishedDeploy() != uint64(svc.Deploy.Number) {
				return "", "", false
			}
			running++
		case reported && st.GetSpecHash() == hash && up(st):
			running++
		case svc.Replicas > 1 && !cp.connected(p.NodeID):
			// An offline server's replica catches up when it is back.
		default:
			return "", "", false
		}
	}
	if running == 0 {
		return "", "", false
	}
	return state.DeploySucceeded, "", true
}

// keepsCrashing reports whether a container crashes so often that its agent
// has stopped it for a while.
func keepsCrashing(st *agentv1.WorkloadStatus) bool {
	return st.GetState() == agentv1.WorkloadState_WORKLOAD_STATE_FAILED && st.GetTrouble().GetRetryAt() != 0
}

func crashedMessage(svc state.Service, ordinal int, t *agentv1.ContainerTrouble) string {
	who := "the new version"
	if svc.Replicas > 1 {
		who = fmt.Sprintf("the new version, in replica %d,", ordinal)
	}
	why := fmt.Sprintf("the last time with exit code %d", t.GetExitCode())
	if t.GetOutOfMemory() {
		why = "the last time because it ran out of memory"
	}
	return who + " started and then kept crashing, " + why
}

// releaseReplicas tells the nodes of a replicated service's other replicas
// that one of its replicas on nodeID changed, so the next replica's turn in
// a deploy can start.
func (cp *ControlPlane) releaseReplicas(ctx context.Context, nodeID string, svc state.Service) {
	for _, p := range svc.Placements() {
		if p.NodeID == "" || p.NodeID == nodeID {
			continue
		}
		if _, err := cp.UpdateDesiredState(ctx, p.NodeID); err != nil {
			cp.log.Warn("tell a replica's node", "service", svc.Label(), "node_id", p.NodeID, "err", err)
		}
	}
}

// offlineAmong are those of nodes that have not been connected for a while, in
// order.
func (cp *ControlPlane) offlineAmong(nodes []state.Node, while time.Duration) []string {
	now := cp.now()
	var out []string
	for _, n := range nodes {
		connected, seen := cp.hub.status(n.ID)
		if connected {
			continue
		}
		since := cp.started
		if seen != nil && seen.After(since) {
			since = *seen
		}
		if now.Sub(since) >= while {
			out = append(out, n.ID)
		}
	}
	slices.Sort(out)
	return out
}

// sweepReplicas starts the replicas of servers offline for ReplicaFailover
// on other servers, and spreads replicas that share a server onto servers
// that run none of them.
func (cp *ControlPlane) sweepReplicas(ctx context.Context) {
	now := cp.now()
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		cp.log.Warn("replicas: list servers", "err", err)
		return
	}
	avoid := cp.offlineAmong(nodes, ReplicaFailover)
	cp.releasePreDeploys(ctx, now)
	change, moves, err := cp.store.SpreadReplicas(ctx, avoid)
	if err != nil {
		cp.log.Warn("replicas: spread", "err", err)
		return
	}
	for _, m := range moves {
		cp.log.Info("replica moved", "service", m.Service, "replica", m.Replica, "from", m.From, "to", m.To,
			"offline", slices.Contains(avoid, m.From))
	}
	if len(moves) > 0 {
		cp.notify(change)
		cp.events.Publish(Event{Kind: EventService})
	}
}
