package controlplane

import (
	"context"
	"slices"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Pre-deploy commands: one server runs a deploy's command, and dokd holds
// every replica back until it has succeeded. See
// docs/adr/0048-pre-deploy-command.md.

// preDeployStep is what a service's node does about the pre-deploy command
// of the service's latest deploy.
func preDeployStep(svc state.Service) agentv1.PreDeployStep {
	switch {
	case svc.StoppedByScan():
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_FAILED
	case svc.WaitingFor() != "":
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_WAIT
	case !svc.NeedsPreDeploy():
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_UNSPECIFIED
	case svc.Deploy.PreDeploy == state.PreDeployFailed || svc.Deploy.Status == state.DeployFailed:
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_FAILED
	case svc.Deploy.Status != state.DeployPending:
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_UNSPECIFIED
	}
	// Only the replica recorded as handed the command runs it, so it never
	// runs twice at once. See pinPreDeploys.
	d := svc.Deploy
	if svc.NodeID != "" && d.PreDeployNode == svc.NodeID && d.PreDeployReplica == max(svc.Replica, 1) {
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN
	}
	return agentv1.PreDeployStep_PRE_DEPLOY_STEP_WAIT
}

// pinPreDeploys records that a node is being handed the command of each
// pending deploy whose first placed replica it runs, unless another replica
// that may be running it already was.
func (cp *ControlPlane) pinPreDeploys(ctx context.Context, nodeID string, services []state.Service) {
	for i := range services {
		svc := &services[i]
		if !svc.NeedsPreDeploy() || svc.Deploy.Status != state.DeployPending || svc.Deploy.PreDeploy != "" || svc.PreDeployRunner() != 0 || svc.WaitingFor() != "" {
			continue
		}
		placements := svc.Placements()
		first := slices.IndexFunc(placements, func(p state.ReplicaNode) bool { return p.NodeID != "" })
		if first < 0 || placements[first].NodeID != nodeID || placements[first].Ordinal != max(svc.Replica, 1) {
			continue
		}
		ok, err := cp.store.SetPreDeployRunner(ctx, svc.ID, svc.Deploy.Number, svc.Deploy.PreDeployNode, nodeID, placements[first].Ordinal)
		if err != nil {
			cp.log.Warn("record the pre-deploy command's server", "service", svc.Label(), "err", err)
			continue
		}
		if ok {
			svc.Deploy.PreDeployNode, svc.Deploy.PreDeployReplica = nodeID, placements[first].Ordinal
		}
	}
}

// releasePreDeploys frees the commands handed to servers that have been gone
// for longer than the command may run: the server has stopped it by then, so
// another may run it.
func (cp *ControlPlane) releasePreDeploys(ctx context.Context, now time.Time) {
	runners, err := cp.store.PreDeployRunners(ctx)
	if err != nil {
		cp.log.Warn("pre-deploy: list the servers running commands", "err", err)
		return
	}
	for _, r := range runners {
		connected, seen := cp.hub.status(r.NodeID)
		if connected {
			continue
		}
		since := cp.started
		if seen != nil && seen.After(since) {
			since = *seen
		}
		if now.Sub(since) < r.Timeout {
			continue
		}
		if _, err := cp.store.SetPreDeployRunner(ctx, r.ServiceID, r.Number, r.NodeID, "", 0); err != nil {
			cp.log.Warn("pre-deploy: free a command", "node_id", r.NodeID, "err", err)
		}
	}
}

// refuseOldAgents fails the pending deploys that need something the agent of
// one of their servers cannot do, and would silently leave out: a pre-deploy
// command, config files, reserved memory and CPU, an entrypoint and user,
// container settings, stopping the old version first, a restart, websites
// without a container, or running once.
// It reports whether it failed any.
func (cp *ControlPlane) refuseOldAgents(ctx context.Context, services []state.Service) (refused bool) {
	for _, svc := range services {
		if svc.Deploy.Status != state.DeployPending {
			continue
		}
		waits := svc.NeedsPreDeploy() && svc.Deploy.PreDeploy == ""
		var node, what string
		for _, p := range svc.Placements() {
			switch {
			case p.NodeID == "":
			case waits && cp.hub.lacksPreDeploy(p.NodeID):
				node, what = p.NodeID, "pre-deploy commands"
			case hasFiles(svc) && cp.hub.lacksFiles(p.NodeID):
				node, what = p.NodeID, "config files"
			case reserves(svc) && cp.hub.lacksReservations(p.NodeID):
				node, what = p.NodeID, "reserved memory and CPU"
			case ownStart(svc) && cp.hub.lacksEntrypoint(p.NodeID):
				node, what = p.NodeID, "an entrypoint or user of the service's own"
			case ownContainer(svc) && cp.hub.lacksContainer(p.NodeID):
				node, what = p.NodeID, "container settings of the service's own"
			case asksStopFirst(svc) && cp.hub.lacksStopFirst(p.NodeID):
				node, what = p.NodeID, "stopping the old version before the new one starts"
			case restarted(svc) && cp.hub.lacksRestarts(p.NodeID):
				node, what = p.NodeID, "restarting a service"
			case isSite(svc) && cp.hub.lacksSites(p.NodeID):
				node, what = p.NodeID, "websites without a container"
			case (svc.Spec.Once != nil || len(svc.Waits) > 0) && cp.hub.lacksOnce(p.NodeID):
				node, what = p.NodeID, "services that run once or wait for others"
			}
		}
		if node == "" {
			continue
		}
		msg := "server " + cp.serverName(ctx, node) +
			" runs an agent too old for " + what + "; upgrade it, then deploy again"
		if cp.finishDeploy(ctx, svc, state.DeployFailed, msg) {
			refused = true
			cp.notifyReplicaNodes(ctx, svc)
		}
	}
	return refused
}

func hasFiles(svc state.Service) bool { return len(svc.Spec.Files) > 0 }

func reserves(svc state.Service) bool {
	return svc.Spec.MemoryReserved > 0 || svc.Spec.CPUReserved > 0
}

func ownStart(svc state.Service) bool { return len(svc.Spec.Entrypoint) > 0 || svc.Spec.User != "" }

func ownContainer(svc state.Service) bool { return svc.Spec.Container != nil }

// asksStopFirst reports whether only the setting has the old version stop
// first: with host ports or volumes every agent does that.
func asksStopFirst(svc state.Service) bool {
	return svc.Spec.StopFirst && len(svc.Spec.Ports) == 0 && len(svc.Spec.Volumes) == 0
}

func restarted(svc state.Service) bool { return svc.Spec.Restarted != 0 }

func isSite(svc state.Service) bool { return svc.Spec.Site != nil }

func onceOrWaits(svc state.Service) bool {
	return svc.Spec.Once != nil || svc.WaitingFor() != "" || svc.StoppedByScan()
}

func (cp *ControlPlane) serverName(ctx context.Context, nodeID string) string {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nodeID
	}
	for _, n := range nodes {
		if n.ID == nodeID && n.Hostname != "" {
			return n.Hostname
		}
	}
	return nodeID
}

// placedState is the desired state of a node's services as its agent may have
// them, and the services that are in it.
func (cp *ControlPlane) placedState(ctx context.Context, node state.Node, services []state.Service,
	builds []state.BuildJob, backups []state.BackupJob) (*agentv1.DesiredState, []state.Service) {
	var held []string
	if cp.hub.lacksPreDeploy(node.ID) {
		services, held = cp.holdBack(ctx, services, state.Service.NeedsPreDeploy)
	} else {
		cp.pinPreDeploys(ctx, node.ID, services)
	}
	if cp.hub.lacksFiles(node.ID) {
		var more []string
		services, more = cp.holdBack(ctx, services, hasFiles)
		held = append(held, more...)
	}
	if cp.hub.lacksReservations(node.ID) {
		var more []string
		services, more = cp.holdBack(ctx, services, reserves)
		held = append(held, more...)
	}
	if cp.hub.lacksEntrypoint(node.ID) {
		var more []string
		services, more = cp.holdBack(ctx, services, ownStart)
		held = append(held, more...)
	}
	if cp.hub.lacksContainer(node.ID) {
		var more []string
		services, more = cp.holdBack(ctx, services, ownContainer)
		held = append(held, more...)
	}
	if cp.hub.lacksStopFirst(node.ID) {
		var more []string
		services, more = cp.holdBack(ctx, services, asksStopFirst)
		held = append(held, more...)
	}
	if cp.hub.lacksRestarts(node.ID) {
		var more []string
		services, more = cp.holdBack(ctx, services, restarted)
		held = append(held, more...)
	}
	if cp.hub.lacksSites(node.ID) {
		var more []string
		services, more = cp.holdBack(ctx, services, isSite)
		held = append(held, more...)
	}
	if cp.hub.lacksOnce(node.ID) {
		// It would start one that runs once again and again.
		services = slices.DeleteFunc(slices.Clone(services), func(svc state.Service) bool { return svc.Spec.Once != nil })
		var more []string
		services, more = cp.holdBack(ctx, services, onceOrWaits)
		held = append(held, more...)
	}
	doc := desiredState(node, services, builds, backups, cp.acmeEmail)
	cp.replicaState(doc, services)
	cp.copyState(doc, services)
	if cp.hub.lacksEdgeRules(node.ID) {
		cp.closeForOldAgent(node, doc)
	}
	for _, w := range doc.Workloads {
		if slices.Contains(held, w.GetName()) {
			w.Hold = true
		}
	}
	return doc, services
}

// holdBack is what an agent is given of the services that need something it
// cannot do, which refuseOldAgents left: their deploy
// failed with nothing to roll back to. Where a deploy once succeeded, what
// runs is held as it is; otherwise there is no version to keep, and the
// service is left out.
func (cp *ControlPlane) holdBack(ctx context.Context, services []state.Service, needs func(state.Service) bool) (kept []state.Service, held []string) {
	for _, svc := range services {
		if !needs(svc) {
			kept = append(kept, svc)
			continue
		}
		deploys, err := cp.store.ListDeploys(ctx, svc.Project, svc.Environment, svc.Name, maxDeploysListed)
		if err != nil {
			cp.log.Warn("agent too old: list deploys", "service", svc.Label(), "err", err)
		}
		if err == nil && !slices.ContainsFunc(deploys, func(d state.Deploy) bool { return d.Status == state.DeploySucceeded }) {
			continue
		}
		kept = append(kept, svc)
		held = append(held, svc.WorkloadName())
	}
	return kept, held
}

// settlePreDeploy records how a pending deploy's pre-deploy command ended,
// once a node reports it. ran is true if the command has just succeeded,
// and svc then says so; a failure ends the deploy.
func (cp *ControlPlane) settlePreDeploy(ctx context.Context, svc *state.Service) (ran bool, err error) {
	number := svc.Deploy.Number
	if svc.Deploy.PreDeploy == state.PreDeployFailed {
		// Recorded, but dokd stopped before it could end the deploy.
		cp.finishDeploy(ctx, *svc, state.DeployFailed, "the pre-deploy command did not succeed")
		return false, nil
	}
	for _, p := range svc.Placements() {
		if p.NodeID == "" {
			continue
		}
		name := svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName()
		st := cp.reports.workloads(p.NodeID)[name].GetPreDeploy()
		if st.GetDeploy() != uint64(number) {
			continue
		}
		var status state.PreDeployStatus
		switch st.GetState() {
		case agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED:
			status = state.PreDeploySucceeded
		case agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED:
			status = state.PreDeployFailed
		default:
			continue
		}
		recorded, err := cp.store.FinishPreDeploy(ctx, svc.ID, number, status, st.GetOutput())
		if err != nil || !recorded {
			return false, err
		}
		cp.log.Info("pre-deploy command finished", "service", svc.Label(), "deploy", number, "status", status)
		svc.Deploy.PreDeploy = status
		cp.emit(EventDeploy, svc.Project, svc.Environment, svc.Name)
		if status == state.PreDeployFailed {
			cp.finishDeploy(ctx, *svc, state.DeployFailed, "pre-deploy command "+st.GetMessage())
		}
		// The node that ran it can clean up, and the others can go ahead, or
		// learn that they must not.
		cp.notifyReplicaNodes(ctx, *svc)
		return status == state.PreDeploySucceeded, nil
	}
	return false, nil
}

func (cp *ControlPlane) notifyReplicaNodes(ctx context.Context, svc state.Service) {
	for _, p := range svc.Placements() {
		if p.NodeID == "" {
			continue
		}
		if _, err := cp.UpdateDesiredState(ctx, p.NodeID); err != nil {
			cp.log.Warn("tell a service's node", "service", svc.Label(), "node_id", p.NodeID, "err", err)
		}
	}
}

// SetPreDeploy sets a service's pre-deploy command, or removes it if p is
// nil, and deploys the change.
func (cp *ControlPlane) SetPreDeploy(ctx context.Context, project, env, name string, p *workload.PreDeploy) (ServiceView, error) {
	svc, change, err := cp.store.SetPreDeploy(ctx, project, env, name, p, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("pre-deploy command set", "service", svc.Label(), "set", p != nil)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// GetPreDeployLog returns what a deploy's pre-deploy command did.
func (cp *ControlPlane) GetPreDeployLog(ctx context.Context, project, env, name string, number int) (state.PreDeployLog, error) {
	out, err := cp.store.GetPreDeployLog(ctx, project, env, name, number)
	if err != nil {
		return out, storeErr(err)
	}
	return out, nil
}
