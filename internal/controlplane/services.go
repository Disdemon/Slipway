package controlplane

import (
	"context"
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

// set records a node's report. It reports whether the workloads or edge
// proxy differ from the node's previous report.
func (r *reports) set(nodeID string, req *agentv1.ReportStatusRequest, at time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	prev, had := r.byID[nodeID]
	r.byID[nodeID] = report{req: proto.Clone(req).(*agentv1.ReportStatusRequest), at: at}
	if !had {
		return true
	}
	if !proto.Equal(prev.req.GetProxy(), req.GetProxy()) || len(prev.req.GetWorkloads()) != len(req.GetWorkloads()) {
		return true
	}
	for i, w := range req.GetWorkloads() {
		if !proto.Equal(prev.req.GetWorkloads()[i], w) {
			return true
		}
	}
	return false
}

// workloads returns the statuses a node last reported, by workload name.
func (r *reports) workloads(nodeID string) map[string]*agentv1.WorkloadStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]*agentv1.WorkloadStatus{}
	if rep, ok := r.byID[nodeID]; ok {
		for _, w := range rep.req.GetWorkloads() {
			out[w.GetName()] = w
		}
	}
	return out
}

// proxy returns what a node last reported about its edge proxy.
func (r *reports) proxy(nodeID string) *ProxyStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.byID[nodeID].req.GetProxy()
	if p == nil {
		return nil
	}
	return &ProxyStatus{State: stateName(p.GetState()), Message: p.GetMessage()}
}

// builds returns the build statuses a node last reported, by workload and
// number.
func (r *reports) builds(nodeID string) map[string]*agentv1.BuildStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]*agentv1.BuildStatus{}
	if rep, ok := r.byID[nodeID]; ok {
		for _, b := range rep.req.GetBuilds() {
			out[buildKey(b)] = b
		}
	}
	return out
}

// desiredState builds a node's desired state from the services placed on it
// and the builds it should run.
func desiredState(node state.Node, services []state.Service, builds []state.BuildJob, acmeEmail string) *agentv1.DesiredState {
	doc := &agentv1.DesiredState{
		NodeId:     node.ID,
		Generation: node.Generation,
		Proxy:      &agentv1.ProxySettings{AcmeEmail: acmeEmail},
	}
	if node.Builder != nil {
		doc.Builder = &agentv1.BuilderSettings{CpuMillis: node.Builder.CPUMillis, MemoryBytes: node.Builder.MemoryBytes}
		for _, b := range builds {
			doc.Builds = append(doc.Builds, &agentv1.Build{
				Workload:   b.Workload,
				Number:     uint64(b.Number),
				Repository: b.Source.Repository,
				Commit:     b.Commit,
				Dockerfile: b.Source.Dockerfile,
				Context:    b.Source.Context,
				Image:      b.Image,
				Private:    b.Private,
			})
		}
	}
	for _, svc := range services {
		if svc.Spec.Image == "" {
			continue // built from git, before its first build
		}
		w := svc.Workload()
		pw := w.Proto()
		pw.Deploy = uint64(svc.Deploy.Number)
		pw.DiscardVolumes = svc.Preview
		doc.Workloads = append(doc.Workloads, pw)
		for _, d := range svc.Domains {
			doc.Routes = append(doc.Routes, &agentv1.Route{Domain: d.Host, Workload: w.Name, Port: uint32(d.Port)})
		}
	}
	return doc
}

func (r *reports) forget(nodeID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.byID, nodeID)
}

// ---- Projects ----

// CreateProject creates an empty project.
func (cp *ControlPlane) CreateProject(ctx context.Context, name string) (state.Project, error) {
	p, err := cp.store.CreateProject(ctx, name, cp.now())
	if err != nil {
		return state.Project{}, storeErr(err)
	}
	cp.log.Info("project created", "project", name)
	cp.emit(EventProject, name, "")
	return p, nil
}

// ListProjects returns every project.
func (cp *ControlPlane) ListProjects(ctx context.Context) ([]state.Project, error) {
	return cp.store.ListProjects(ctx)
}

// DeleteProject removes a project that has no services.
func (cp *ControlPlane) DeleteProject(ctx context.Context, name string) error {
	if err := cp.store.DeleteProject(ctx, name); err != nil {
		return err
	}
	cp.log.Info("project deleted", "project", name)
	cp.emit(EventProject, name, "")
	return nil
}

// ---- Services ----

// ServiceView is a service with what its node last reported about it.
type ServiceView struct {
	state.Service
	// Status is nil while the service is unplaced or its node has not
	// reported it yet.
	Status *WorkloadStatus `json:"status,omitempty"`
}

// WorkloadStatus is what a node reported about one workload.
type WorkloadStatus struct {
	State       string `json:"state"` // starting, running, stopped, failed
	ContainerID string `json:"container_id,omitempty"`
	Message     string `json:"message,omitempty"`
	// Current is false while the node still runs an older spec.
	Current bool `json:"current"`
}

// PutService creates or replaces a service with its options, places it and
// tells the nodes involved.
// A service built from git builds its branch when it is new to git, its
// source changed, or it has no image yet.
func (cp *ControlPlane) PutService(ctx context.Context, project string, spec workload.Spec, opts state.ServiceOptions) (ServiceView, error) {
	commit, err := cp.prepareGit(ctx, project, spec.Name, &opts)
	if err != nil {
		return ServiceView{}, err
	}
	svc, change, err := cp.store.PutService(ctx, project, spec, opts, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventService, project, spec.Name)
	if len(change.Nodes) > 0 || svc.NodeID == "" {
		source := spec.Image
		if svc.Git != nil {
			source = svc.Git.Repository + "#" + svc.Git.Branch
		}
		cp.log.Info("service set", "project", project, "service", spec.Name, "source", source,
			"node_id", svc.NodeID, "pinned", opts.PinnedNode != "", "domains", len(svc.Domains))
	}
	if commit != "" {
		b, err := cp.queueBuild(ctx, svc, state.BuildRequest{Commit: commit, Trigger: state.TriggerChange})
		if err != nil {
			return ServiceView{}, err
		}
		svc.Build = b.BuildSummary
	}
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// DeleteService removes a service and tells its node.
func (cp *ControlPlane) DeleteService(ctx context.Context, project, name string) error {
	change, err := cp.store.DeleteService(ctx, project, name)
	if err != nil {
		return err
	}
	cp.notify(change)
	cp.emit(EventService, project, name)
	cp.log.Info("service deleted", "project", project, "service", name)
	return nil
}

// ListServices returns a project's services, or every service if project is
// empty, with their reported status.
func (cp *ControlPlane) ListServices(ctx context.Context, project string) ([]ServiceView, error) {
	services, err := cp.store.ListServices(ctx, project)
	if err != nil {
		return nil, err
	}
	byNode := map[string]map[string]*agentv1.WorkloadStatus{}
	out := make([]ServiceView, 0, len(services))
	for _, svc := range services {
		reported, ok := byNode[svc.NodeID]
		if !ok {
			reported = cp.reports.workloads(svc.NodeID)
			byNode[svc.NodeID] = reported
		}
		out = append(out, cp.view(svc, reported))
	}
	return out, nil
}

func (cp *ControlPlane) view(svc state.Service, reported map[string]*agentv1.WorkloadStatus) ServiceView {
	v := ServiceView{Service: svc}
	if svc.NodeID == "" {
		return v
	}
	w := svc.Workload()
	if st, ok := reported[w.Name]; ok {
		v.Status = &WorkloadStatus{
			State:       stateName(st.GetState()),
			ContainerID: st.GetContainerId(),
			Message:     st.GetMessage(),
			Current:     st.GetSpecHash() == w.Hash(),
		}
	}
	return v
}

func stateName(s agentv1.WorkloadState) string {
	name := strings.TrimPrefix(s.String(), "WORKLOAD_STATE_")
	return strings.ToLower(name)
}

// GetService returns one service with its reported status.
func (cp *ControlPlane) GetService(ctx context.Context, project, name string) (ServiceView, error) {
	svc, err := cp.store.GetService(ctx, project, name)
	if err != nil {
		return ServiceView{}, err
	}
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// Redeploy starts a new deploy of a service's current spec: fresh
// containers, health-checked like any deploy.
func (cp *ControlPlane) Redeploy(ctx context.Context, project, name string) (ServiceView, error) {
	svc, change, err := cp.store.Redeploy(ctx, project, name, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventService, project, name)
	cp.log.Info("service redeployed", "project", project, "service", name, "deploy", svc.Deploy.Number)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// SetEnv replaces a service's environment variables and deploys the change.
func (cp *ControlPlane) SetEnv(ctx context.Context, project, name string, env map[string]string) (ServiceView, error) {
	svc, change, err := cp.store.SetEnv(ctx, project, name, env, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventService, project, name)
	cp.log.Info("environment set", "project", project, "service", name, "variables", len(env), "deploy", svc.Deploy.Number)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}
