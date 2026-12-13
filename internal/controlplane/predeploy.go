package controlplane

import (
	"context"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

// Pre-deploy commands: one server runs a deploy's command, and slipd holds
// every replica back until it has succeeded. See
// docs/adr/0048-pre-deploy-command.md.

// preDeployStep is what a service's node does about the pre-deploy command
// of the service's latest deploy.
func preDeployStep(svc state.Service) agentv1.PreDeployStep {
	switch {
	case !svc.NeedsPreDeploy():
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_UNSPECIFIED
	case svc.Deploy.PreDeploy == state.PreDeployFailed || svc.Deploy.Status == state.DeployFailed:
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_FAILED
	case svc.Deploy.Status != state.DeployPending:
		return agentv1.PreDeployStep_PRE_DEPLOY_STEP_UNSPECIFIED
	}
	// The first replica with a server runs it; the others wait, even if that
	// server is offline, so the command never runs twice at once.
	for _, p := range svc.Placements() {
		if p.NodeID == "" {
			continue
		}
		if p.Ordinal == max(svc.Replica, 1) {
			return agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN
		}
		break
	}
	return agentv1.PreDeployStep_PRE_DEPLOY_STEP_WAIT
}

// settlePreDeploy records how a pending deploy's pre-deploy command ended,
// once a node reports it. ran is true if the command has just succeeded,
// and svc then says so; a failure ends the deploy.
func (cp *ControlPlane) settlePreDeploy(ctx context.Context, svc *state.Service) (ran bool, err error) {
	number := svc.Deploy.Number
	if svc.Deploy.PreDeploy == state.PreDeployFailed {
		// Recorded, but slipd stopped before it could end the deploy.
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
