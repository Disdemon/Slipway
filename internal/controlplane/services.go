package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// reports keeps the latest status report from each node, in memory: a fresh
// report arrives whenever a node reconnects.
type reports struct {
	mu   sync.Mutex
	byID map[string]report
	// at which address each node's workloads were reached last, also before
	// dokd started.
	addresses map[string]map[string]string
}

type report struct {
	req *agentv1.ReportStatusRequest
	at  time.Time
}

func newReports() *reports {
	return &reports{byID: map[string]report{}, addresses: map[string]map[string]string{}}
}

// withoutWorkloads reports whether a report says nothing about workloads: an
// agent that has just started may not have looked at them yet.
func withoutWorkloads(req *agentv1.ReportStatusRequest) bool {
	return req.GetGeneration() == 0 && len(req.GetWorkloads()) == 0
}

// set records a node's report. It reports whether the workloads or edge
// proxy differ from the node's previous report.
func (r *reports) set(nodeID string, req *agentv1.ReportStatusRequest, at time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !withoutWorkloads(req) {
		now := map[string]string{}
		for _, w := range req.GetWorkloads() {
			if w.GetAddress() != "" {
				now[w.GetName()] = w.GetAddress()
			}
		}
		r.addresses[nodeID] = now
	}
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

// at returns when a node last reported, or the zero time.
func (r *reports) at(nodeID string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byID[nodeID].at
}

// address is where a node's workload was reached last, or empty.
func (r *reports) address(nodeID, workload string) string {
	return r.addressesOf(nodeID)[workload]
}

func (r *reports) addressesOf(nodeID string) map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.addresses[nodeID] // replaced as a whole, never changed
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

// lastPrune returns the image cleanup a node last reported.
func (r *reports) lastPrune(nodeID string) *agentv1.PruneReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byID[nodeID].req.GetLastPrune()
}

// last returns the whole report a node sent last, nil if none. It must not be
// changed.
func (r *reports) last(nodeID string) *agentv1.ReportStatusRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byID[nodeID].req
}

// system returns what a node last said of its operating system, nil if
// nothing.
func (r *reports) system(nodeID string) *agentv1.SystemStatus { return r.last(nodeID).GetSystem() }

// logs returns what a node last reported of its stored logs, nil if nothing.
func (r *reports) logs(nodeID string) *agentv1.LogsStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byID[nodeID].req.GetLogs()
}

// proxy returns what a node last reported about its edge proxy.
func (r *reports) proxy(nodeID string) *ProxyStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.byID[nodeID].req.GetProxy()
	if p == nil {
		return nil
	}
	return &ProxyStatus{State: stateName(p.GetState()), Message: p.GetMessage(), TunnelMessage: p.GetTunnelMessage()}
}

// builds returns the build statuses a node last reported, by workload and
// number.
func (r *reports) backups(nodeID string) map[string]*agentv1.BackupStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]*agentv1.BackupStatus{}
	if rep, ok := r.byID[nodeID]; ok {
		for _, b := range rep.req.GetBackups() {
			out[backupKey(b)] = b
		}
	}
	return out
}

// moves returns what a node last reported about its parts in moves.
func (r *reports) moves(nodeID string) []*agentv1.MoveStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byID[nodeID].req.GetMoves()
}

// cronRuns returns the cron run statuses a node last reported, by job and
// number.
func (r *reports) cronRuns(nodeID string) map[string]*agentv1.CronRunStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]*agentv1.CronRunStatus{}
	if rep, ok := r.byID[nodeID]; ok {
		for _, c := range rep.req.GetCronRuns() {
			out[cronRunKey(c)] = c
		}
	}
	return out
}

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
func desiredState(node state.Node, services []state.Service, builds []state.BuildJob, backups []state.BackupJob, acmeEmail string) *agentv1.DesiredState {
	doc := &agentv1.DesiredState{
		NodeId:     node.ID,
		Generation: node.Generation,
		Proxy:      &agentv1.ProxySettings{AcmeEmail: acmeEmail, Switched: node.Switched},
		Backups:    backupJobs(backups, services),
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
				Variables:  b.Variables,
				Builder:    b.Source.BuildWith(),

				StartCommand:   b.StartCommand,
				TimeoutSeconds: uint32(b.Source.BuildTimeout() / time.Second),
			})
		}
	}
	routed := map[string][]*agentv1.Route{} // by service ID
	for _, svc := range services {
		if svc.Spec.Image == "" || svc.Restoring() {
			// Nothing runs yet (built from git before its first build, or its
			// volume is being filled), but a maintenance page or a redirect
			// still answers.
			if _, ok := routed[svc.ID]; !ok && answersAlone(svc) {
				routed[svc.ID] = []*agentv1.Route{}
				for _, d := range svc.Domains {
					doc.Routes = append(doc.Routes, route(svc, svc.Workload().Name, d))
				}
			}
			continue
		}
		w := svc.Workload()
		if svc.PITR != nil && svc.Database != nil && svc.Database.Engine == state.EnginePostgres && svc.Replica <= 1 &&
			// What it wrote is shipped once it has settled on one server.
			!svc.OfflineForMove() {
			doc.PitrWorkloads = append(doc.PitrWorkloads, w.Name)
		}
		pw := w.Proto()
		if svc.Database != nil {
			// Restarting or pausing a database can make things worse: it is
			// left to Docker and to its owner. Not part of the spec's hash.
			if pw.Health == nil {
				pw.Health = &agentv1.HealthCheck{}
			}
			pw.Health.NoRestart = true
		}
		if svc.NeedsData {
			for _, v := range w.Volumes {
				if svc.Database != nil && v.Path == svc.Database.DataPath() {
					pw.NeedsVolume = v.Name
				}
			}
		}
		pw.Deploy = uint64(svc.Deploy.Number)
		pw.DiscardVolumes = svc.Preview
		pw.PreDeployStep = preDeployStep(svc)
		pw.Waiting = svc.WaitingFor()
		if svc.StoppedByScan() {
			pw.Waiting = "stopped by the image scan"
		}
		pw.Subdomains = svc.Database.Subdomains(w.Env)
		pw.OnceDone = svc.Spec.Once != nil && svc.Deploy.Status != state.DeployPending
		if svc.CannotSleep() == "" {
			pw.SleepAfterSeconds = uint32(svc.SleepAfter * 60)
		}
		// From the same read as the service itself, so that no version of the
		// document runs a service here whose files are leaving, or that the
		// new server may still run.
		if svc.OfflineForMove() && svc.ActiveMove().FromNode == node.ID {
			pw.Stopped = "It is being moved to another server."
		}
		doc.Workloads = append(doc.Workloads, pw)
		// Another replica of a service already routed here serves its
		// domains too.
		if routes, ok := routed[svc.ID]; ok {
			for _, r := range routes {
				r.LocalWorkloads = append(r.LocalWorkloads, w.Name)
			}
			continue
		}
		routed[svc.ID] = []*agentv1.Route{}
		for _, d := range svc.Domains {
			r := route(svc, w.Name, d)
			doc.Routes = append(doc.Routes, r)
			routed[svc.ID] = append(routed[svc.ID], r)
		}
	}
	return doc
}

func (r *reports) forget(nodeID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.byID, nodeID)
	delete(r.addresses, nodeID)
}

// ---- Projects ----

// CreateProject creates a project with an empty production environment.
func (cp *ControlPlane) CreateProject(ctx context.Context, name string) (state.Project, error) {
	p, err := cp.store.CreateProject(ctx, name, cp.now())
	if err != nil {
		return state.Project{}, storeErr(err)
	}
	cp.log.Info("project created", "project", name)
	cp.emit(EventProject, name, "", "")
	return p, nil
}

// ListProjects returns every project.
func (cp *ControlPlane) ListProjects(ctx context.Context) ([]state.Project, error) {
	return cp.store.ListProjects(ctx)
}

// DeleteProject removes a project and its services: as many, previews'
// aside, as the caller saw and agreed to, or nothing goes. Their volumes stay
// on the servers.
func (cp *ControlPlane) DeleteProject(ctx context.Context, name string, services int) error {
	if services > 0 {
		all, err := cp.store.ListServices(ctx, name, "")
		if err != nil {
			return storeErr(err)
		}
		lasting := 0
		for _, svc := range all {
			if !svc.Preview {
				lasting++
			}
		}
		if lasting != services {
			return storeErr(fmt.Errorf("%w: project %s has %d service(s) now, not %d: nothing was deleted", state.ErrConflict, name, lasting, services))
		}
		if len(all) > lasting {
			if _, err := cp.DisablePreviews(ctx, name); err != nil {
				return err
			}
		}
	}
	change, err := cp.store.DeleteProject(ctx, name, services)
	if err != nil {
		return storeErr(err)
	}
	cp.notify(change)
	cp.log.Info("project deleted", "project", name, "services", services)
	cp.emit(EventProject, name, "", "")
	return nil
}

// ---- Environments ----

// EnvironmentCopy is what making an environment did.
type EnvironmentCopy struct {
	Environment state.Environment `json:"environment"`
	Services    []ServiceView     `json:"services"`
	// Building names the services being built from git.
	Building []string `json:"building,omitempty"`
	// Notes say what was not copied, did not resolve or did not build.
	Notes []string `json:"notes,omitempty"`
}

// CreateEnvironment makes an environment of a project: empty, or a copy of
// the services of environment from, without their secrets or domains.
// Copies built from git build the head of their branch, and copies of
// uploaded source with build variables build that source again.
func (cp *ControlPlane) CreateEnvironment(ctx context.Context, project, name, from string) (EnvironmentCopy, error) {
	res, err := cp.store.CreateEnvironment(ctx, project, name, from, cp.now())
	if err != nil {
		return EnvironmentCopy{}, storeErr(err)
	}
	cp.notify(res.Change)
	cp.emit(EventProject, project, name, "")
	cp.log.Info("environment created", "project", project, "environment", name, "from", from,
		"services", len(res.Services), "builds", len(res.Build))
	out := EnvironmentCopy{Environment: res.Environment, Notes: res.Notes, Services: []ServiceView{}}
	building, notes := cp.buildCopies(ctx, res.Build, res.Uploads)
	out.Building, out.Notes = building, append(out.Notes, notes...)
	for _, svc := range res.Services {
		svc, err := cp.store.GetService(ctx, project, name, svc.Name)
		if err != nil {
			return out, err
		}
		out.Services = append(out.Services, cp.view(svc, cp.reports.workloads(svc.NodeID)))
	}
	return out, nil
}

// buildCopies queues the first builds of services copied to an environment,
// and returns those it did, and why it did not the others.
func (cp *ControlPlane) buildCopies(ctx context.Context, services []state.Service, uploads map[string]string) (building, notes []string) {
	for _, svc := range services {
		commit, err := cp.copyCommit(ctx, svc, uploads[svc.Name])
		if err == nil {
			_, err = cp.queueBuild(ctx, svc, state.BuildRequest{Commit: commit, Trigger: state.TriggerChange})
		}
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s was not built: %v", svc.Name, err))
			continue
		}
		building = append(building, svc.Name)
	}
	return building, notes
}

// copyCommit is what a new copy of a service builds: the uploaded source
// named, or else the head of its branch.
func (cp *ControlPlane) copyCommit(ctx context.Context, svc state.Service, upload string) (string, error) {
	if upload != "" {
		if !cp.sources.Has(upload) {
			return "", errors.New("its uploaded source is gone: run dok up")
		}
		return upload, nil
	}
	token, err := cp.gitToken(ctx, svc.ID, *svc.Git)
	if err != nil {
		return "", err
	}
	return cp.resolve(ctx, *svc.Git, token)
}

// DeleteEnvironment removes an environment and its services. Removing a
// preview says so on its pull request.
func (cp *ControlPlane) DeleteEnvironment(ctx context.Context, project, name, reason string) (state.Environment, error) {
	env, change, err := cp.store.DeleteEnvironment(ctx, project, name)
	if err != nil {
		return env, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventProject, project, name, "")
	if p := env.Preview; p != nil {
		cp.log.Info("preview removed", "project", project, "environment", name, "of", p.Of(), "reason", reason)
		cp.previewComment(*p, nil, "The preview was removed: "+reason+".")
	} else {
		cp.log.Info("environment removed", "project", project, "environment", name)
	}
	return env, nil
}

// ---- Services ----

// ServiceView is a service with what its node last reported about it.
type ServiceView struct {
	state.Service
	// Status is nil while the service is unplaced or its node has not
	// reported it yet. With replicas, it is the first replica's.
	Status *WorkloadStatus `json:"status,omitempty"`
	// ReplicaStatus lists every replica of a service with more than one.
	ReplicaStatus []ReplicaStatus `json:"replica_status,omitempty"`
	// AutoscaleStatus is what automatic scaling makes of it now; nil until
	// DokForge has looked.
	AutoscaleStatus *AutoscaleStatus `json:"autoscale_status,omitempty"`
	// FailoverStatus is how the second copy of a database does; nil without.
	FailoverStatus *FailoverStatus `json:"failover_status,omitempty"`
	// InUse is what it uses now; only ListServices fills it in.
	InUse *InUse `json:"in_use,omitempty"`
	// CannotSleep says why it does not sleep, whatever its setting.
	CannotSleep string `json:"cannot_sleep,omitempty"`
	// Notes, in the answer to a change, say what it did not do.
	Notes []string `json:"notes,omitempty"`
}

// WorkloadStatus is what a node reported about one workload.
type WorkloadStatus struct {
	State       string `json:"state"` // starting, running, asleep, stopped, failed
	ContainerID string `json:"container_id,omitempty"`
	Message     string `json:"message,omitempty"`
	// Current is false while the node still runs an older spec.
	Current bool `json:"current"`
	// Trouble is what is wrong with the container, or went wrong lately.
	Trouble *Trouble `json:"trouble,omitempty"`
	// Sleep is when a service that may sleep did.
	Sleep *SleepStatus `json:"sleep,omitempty"`
}

// SleepStatus is when a service that may sleep did.
type SleepStatus struct {
	AsleepSince *time.Time `json:"asleep_since,omitempty"`
	WokenAt     *time.Time `json:"woken_at,omitempty"`
	// WakeMillis is how long it took to answer when it last woke.
	WakeMillis uint32 `json:"wake_ms,omitempty"`
}

// PutService creates or replaces a service with its options, places it and
// tells the nodes involved.
// A service built from git builds its branch when it is new to git, its
// source changed, or it has no image yet.
func (cp *ControlPlane) PutService(ctx context.Context, project, env string, spec workload.Spec, opts state.ServiceOptions) (ServiceView, error) {
	for _, d := range opts.Domains {
		if err := cp.checkDomain(ctx, d.Host); err != nil {
			return ServiceView{}, err
		}
	}
	if opts.Git != nil {
		turn, done := cp.inTurn(ctx, opts.Git.Repository, turnWait)
		defer done()
		ctx = turn
	}
	commit, err := cp.prepareGit(ctx, project, env, spec.Name, &opts)
	if err != nil {
		return ServiceView{}, err
	}
	opts.Build = cp.sourceBuild(ctx, opts.Git, commit)
	gated := false
	if old, err := cp.store.GetService(ctx, project, env, spec.Name); err == nil && old.Git != nil && old.Git.Waits() {
		gated = true
	}
	svc, change, err := cp.store.PutService(ctx, project, env, spec, opts, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.hookSource(svc, gated)
	if len(change.Nodes) > 0 || svc.NodeID == "" {
		source := spec.Image
		if svc.Git != nil {
			source = svc.Git.Repository + "#" + svc.Git.Branch
		}
		cp.log.Info("service set", "service", svc.Label(), "source", source,
			"node_id", svc.NodeID, "pinned", opts.PinnedNode != "", "domains", len(svc.Domains))
	}
	view := cp.view(svc, cp.reports.workloads(svc.NodeID))
	view.Notes = notRebuiltNotes(change)
	return view, nil
}

// sourceBuild is the build a change to a service's source queues, or nil if
// there is no commit to build.
func (cp *ControlPlane) sourceBuild(ctx context.Context, git *state.GitSource, commit string) *state.BuildRequest {
	if commit == "" {
		return nil
	}
	b := &state.BuildRequest{Commit: commit, Trigger: state.TriggerChange, Offline: cp.offlineFor(ctx, ReplicaFailover)}
	// Built because a push applied its file: it waits for CI as any pushed
	// commit does.
	if git.Waits() && isFromPush(ctx) {
		b.Trigger = state.TriggerPush
	}
	return b
}

// hookSource has the repository of a service tell of its pushes. gated says
// whether the service waited for CI before.
func (cp *ControlPlane) hookSource(svc state.Service, gated bool) {
	if svc.Git == nil {
		return
	}
	// Only when the gate is new does a webhook it has need more events.
	if svc.Git.Waits() && !gated {
		cp.refreshHook(svc.Git.Repository)
	} else {
		cp.hookRepository(svc.Git.Repository)
	}
}

// SetSource changes what a service is built from: another repository, branch,
// folder, Dockerfile or builder. What the change does not name besides, such
// as the paths it watches, stays. It builds when the source is another one,
// and runs what it ran until the build is done.
func (cp *ControlPlane) SetSource(ctx context.Context, project, env, name string, git state.GitSource, token *string) (ServiceView, error) {
	ctx, done := cp.inTurn(ctx, git.Repository, turnWait)
	defer done()
	old, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if (state.GitSource{Repository: git.Repository}).Uploaded() {
		return ServiceView{}, invalidArg("say which repository %s is built from", old.Label())
	}
	gated := false
	if old.Git != nil {
		gated = old.Git.Waits()
		if git.Watch == nil {
			git.Watch = old.Git.Watch
		}
	}
	opts := state.ServiceOptions{Git: &git, GitToken: token}
	commit, err := cp.prepareGit(ctx, project, env, name, &opts)
	if err != nil {
		return ServiceView{}, err
	}
	svc, change, err := cp.store.SetSource(ctx, project, env, name,
		state.SourceChange{Git: *opts.Git, Token: token, Build: cp.sourceBuild(ctx, opts.Git, commit)}, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.hookSource(svc, gated)
	cp.log.Info("source set", "service", svc.Label(), "repository", svc.Git.Repository, "branch", svc.Git.Branch, "builds", commit != "")
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// notRebuiltNotes tells whoever made a change which services still run an
// image built with the old variables, and what to do about it.
func notRebuiltNotes(change state.Change) []string {
	var notes []string
	for _, n := range change.NotRebuilt {
		svc := n.Service
		where := ""
		if svc.Project != "default" {
			where += " --project " + svc.Project
		}
		if svc.Environment != state.DefaultEnvironment {
			where += " --environment " + svc.Environment
		}
		how := "dok up, with the code you want"
		if svc.Git != nil && !svc.Git.Uploaded() {
			how = "dok deploy" + where + " " + svc.Name
			if n.Commit != "" {
				how = "dok deploy" + where + " --commit " + n.Commit + " " + svc.Name + ", for the commit it runs"
			}
		}
		notes = append(notes, fmt.Sprintf("%s was not built with the new values, because %s. To build it with them: %s",
			svc.Label(), n.Reason, how))
	}
	return notes
}

// changed tells the nodes about a change to a service and its environment,
// whose other services may have been deployed again with it.
func (cp *ControlPlane) changed(svc state.Service, change state.Change) {
	cp.notify(change)
	cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
}

// DeleteService removes a service and tells its node.
func (cp *ControlPlane) DeleteService(ctx context.Context, project, env, name string) error {
	change, err := cp.store.DeleteService(ctx, project, env, name)
	if err != nil {
		return storeErr(err)
	}
	cp.notify(change)
	cp.releaseWaiting(ctx)
	cp.emit(EventService, project, env, name)
	cp.log.Info("service deleted", "project", project, "environment", env, "service", name)
	return nil
}

// ListServices returns the services of an environment of a project, of all
// its environments if env is empty, or every service if project is empty
// too, with their reported status.
func (cp *ControlPlane) ListServices(ctx context.Context, project, env string) ([]ServiceView, error) {
	services, err := cp.store.ListServices(ctx, project, env)
	if err != nil {
		return nil, err
	}
	inUse, err := cp.inUse(ctx)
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
		v := cp.view(svc, reported)
		for _, p := range svc.Placements() {
			if u, ok := inUse[svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName()]; ok && (v.InUse == nil || u.Memory > v.InUse.Memory) {
				v.InUse = &u
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (cp *ControlPlane) view(svc state.Service, reported map[string]*agentv1.WorkloadStatus) ServiceView {
	v := ServiceView{Service: svc, CannotSleep: cp.cannotSleep(svc)}
	if svc.Replicas > 1 {
		v.ReplicaStatus = cp.replicaStatuses(svc)
	}
	if svc.Autoscale != nil {
		v.AutoscaleStatus = cp.scaler.get(svc.ID)
	}
	if svc.NodeID == "" {
		return v
	}
	v.FailoverStatus = cp.failoverStatus(svc)
	w := svc.Workload()
	if st, ok := reported[w.Name]; ok {
		v.Status = cp.workloadStatus(svc, st, w.Hash())
	}
	return v
}

func stateName(s agentv1.WorkloadState) string {
	name := strings.TrimPrefix(s.String(), "WORKLOAD_STATE_")
	return strings.ToLower(name)
}

// GetService returns one service with its reported status.
func (cp *ControlPlane) GetService(ctx context.Context, project, env, name string) (ServiceView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, err
	}
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// Redeploy starts a new deploy of a service's current spec: fresh
// containers, health-checked like any deploy.
func (cp *ControlPlane) Redeploy(ctx context.Context, project, env, name string) (ServiceView, error) {
	svc, change, err := cp.store.Redeploy(ctx, project, env, name, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("service redeployed", "service", svc.Label(), "deploy", svc.Deploy.Number)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// SetEnv changes a service's variables and secrets and deploys the change,
// with the services that refer to them.
func (cp *ControlPlane) SetEnv(ctx context.Context, project, env, name string, change state.EnvChange) (ServiceView, error) {
	svc, ch, err := cp.store.SetEnv(ctx, project, env, name, change, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, ch)
	cp.log.Info("variables set", "service", svc.Label(), "variables", len(svc.Spec.Env), "secrets", len(svc.SecretKeys),
		"deploy", svc.Deploy.Number)
	view := cp.view(svc, cp.reports.workloads(svc.NodeID))
	view.Notes = notRebuiltNotes(ch)
	return view, nil
}

// Shared returns an environment's shared variables.
func (cp *ControlPlane) Shared(ctx context.Context, project, env string) (SharedView, error) {
	v, err := cp.store.GetShared(ctx, project, env)
	return SharedView{SharedVariables: v}, storeErr(err)
}

// SharedView is an environment's shared variables. After a change, Notes say
// which services still run an image with the old values.
type SharedView struct {
	state.SharedVariables
	Notes []string `json:"notes,omitempty"`
}

// SetShared changes an environment's shared variables, and deploys the
// services that refer to what changed.
func (cp *ControlPlane) SetShared(ctx context.Context, project, env string, change state.EnvChange) (SharedView, error) {
	v, ch, err := cp.store.SetShared(ctx, project, env, change, cp.now())
	if err != nil {
		return SharedView{}, storeErr(err)
	}
	cp.notify(ch)
	cp.emit(EventProject, project, env, "")
	cp.log.Info("shared variables set", "project", project, "environment", env, "variables", len(v.Env), "secrets", len(v.SecretKeys))
	return SharedView{SharedVariables: v, Notes: notRebuiltNotes(ch)}, nil
}

// DuplicateService makes a new service with the settings of another one of
// its environment, and builds it if it is built from source.
func (cp *ControlPlane) DuplicateService(ctx context.Context, project, env, from, name string) (ServiceView, error) {
	res, err := cp.store.DuplicateService(ctx, project, env, from, name, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(res.Service, res.Change)
	cp.log.Info("service duplicated", "service", res.Service.Label(), "from", from)
	if res.Build {
		commit, err := cp.copyCommit(ctx, res.Service, res.Upload)
		if err == nil {
			_, err = cp.queueBuild(ctx, res.Service, state.BuildRequest{Commit: commit, Trigger: state.TriggerChange})
		}
		if err != nil {
			res.Notes = append(res.Notes, fmt.Sprintf("%s was not built: %v", name, err))
		}
	}
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	view := cp.view(svc, cp.reports.workloads(svc.NodeID))
	view.Notes = append(res.Notes, notRebuiltNotes(res.Change)...)
	return view, nil
}

// dashboardHost is the host of the dashboard's main address, or "".
func (cp *ControlPlane) dashboardHost() string {
	u, err := url.Parse(cp.PublicURL())
	if err != nil {
		return ""
	}
	return u.Hostname()
}
