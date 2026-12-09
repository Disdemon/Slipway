package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

// reports keeps the latest status report from each node, in memory: a fresh
// report arrives whenever a node reconnects.
type reports struct {
	mu   sync.Mutex
	byID map[string]report
}

type report struct {
	req *agentv1.ReportStatusRequest
	at  time.Time
}

func newReports() *reports { return &reports{byID: map[string]report{}} }

func (r *reports) set(nodeID string, req *agentv1.ReportStatusRequest, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byID[nodeID] = report{req: proto.Clone(req).(*agentv1.ReportStatusRequest), at: at}
}

func (r *reports) get(nodeID string) (report, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rep, ok := r.byID[nodeID]
	return rep, ok
}

func (r *reports) forget(nodeID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.byID, nodeID)
}

// SetWorkload adds or replaces a workload on a node and pushes the change.
func (cp *ControlPlane) SetWorkload(ctx context.Context, nodeID string, spec workload.Spec) (uint64, error) {
	gen, err := cp.store.PutWorkload(ctx, nodeID, spec)
	if errors.Is(err, state.ErrInvalidWorkload) {
		return 0, fmt.Errorf("%w: %w", ErrInvalidArgument, err)
	}
	if err != nil {
		return 0, err
	}
	cp.hub.notify(nodeID)
	cp.log.Info("workload set", "node_id", nodeID, "workload", spec.Name, "image", spec.Image, "generation", gen)
	return gen, nil
}

// RemoveWorkload removes a workload from a node and pushes the change.
func (cp *ControlPlane) RemoveWorkload(ctx context.Context, nodeID, name string) (uint64, error) {
	gen, err := cp.store.DeleteWorkload(ctx, nodeID, name)
	if err != nil {
		return 0, err
	}
	cp.hub.notify(nodeID)
	cp.log.Info("workload removed", "node_id", nodeID, "workload", name, "generation", gen)
	return gen, nil
}

// NodeWorkloads is a node's desired workloads alongside what it last
// reported.
type NodeWorkloads struct {
	NodeID     string `json:"node_id"`
	Generation uint64 `json:"generation"`
	// ReportedGeneration is the generation the node last reconciled. It lags
	// Generation while a change is being applied.
	ReportedGeneration uint64         `json:"reported_generation"`
	ReportedAt         *time.Time     `json:"reported_at,omitempty"`
	Workloads          []WorkloadView `json:"workloads"`
}

// WorkloadView is a desired workload and its reported status.
type WorkloadView struct {
	workload.Spec
	Status *WorkloadStatus `json:"status,omitempty"`
}

// WorkloadStatus is what the node reported about one workload.
type WorkloadStatus struct {
	State       string `json:"state"` // starting, running, stopped, failed
	ContainerID string `json:"container_id,omitempty"`
	Message     string `json:"message,omitempty"`
	// Current is false while the node still runs an older spec.
	Current bool `json:"current"`
}

// NodeWorkloads returns a node's workloads with their reported status.
func (cp *ControlPlane) NodeWorkloads(ctx context.Context, nodeID string) (NodeWorkloads, error) {
	node, err := cp.store.GetNode(ctx, nodeID)
	if err != nil {
		return NodeWorkloads{}, err
	}
	out := NodeWorkloads{NodeID: node.ID, Generation: node.Generation, Workloads: []WorkloadView{}}
	statuses := map[string]*agentv1.WorkloadStatus{}
	if rep, ok := cp.reports.get(nodeID); ok {
		out.ReportedGeneration = rep.req.GetGeneration()
		at := rep.at
		out.ReportedAt = &at
		for _, w := range rep.req.GetWorkloads() {
			statuses[w.GetName()] = w
		}
	}
	for _, spec := range node.Workloads {
		view := WorkloadView{Spec: spec}
		if st, ok := statuses[spec.Name]; ok {
			view.Status = &WorkloadStatus{
				State:       stateName(st.GetState()),
				ContainerID: st.GetContainerId(),
				Message:     st.GetMessage(),
				Current:     st.GetSpecHash() == spec.Hash(),
			}
		}
		out.Workloads = append(out.Workloads, view)
	}
	return out, nil
}

func stateName(s agentv1.WorkloadState) string {
	name := strings.TrimPrefix(s.String(), "WORKLOAD_STATE_")
	return strings.ToLower(name)
}
