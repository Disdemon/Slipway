package controlplane

import (
	"context"

	"github.com/Disdemon/DokForge/internal/state"
)

// maxDeploysListed bounds one deploy history listing.
const maxDeploysListed = 100

// settleDeploys works out the outcome of the pending deploys of the
// services with a replica on a node, after the node reported. changed says
// the report differs from the node's last: the next replica of a service
// may then take its turn. See docs/adr/0006-health-gated-deploys-and-rollback.md
// and docs/adr/0034-replicas.md. It returns an error if a pre-deploy
// command's end could not be recorded, so the node reports it again.
func (cp *ControlPlane) settleDeploys(ctx context.Context, nodeID string, changed bool) error {
	pending, err := cp.store.PendingDeploys(ctx, nodeID)
	if err != nil {
		cp.log.Warn("look up pending deploys", "node_id", nodeID, "err", err)
		return nil
	}
	var unrecorded error
	for _, svc := range pending {
		if svc.OfflineForMove() {
			continue // it has no place to run until the move ends
		}
		if svc.NeedsPreDeploy() {
			ran, err := cp.settlePreDeploy(ctx, &svc)
			if err != nil {
				cp.log.Warn("record pre-deploy command", "service", svc.Label(), "deploy", svc.Deploy.Number, "err", err)
				unrecorded = err
			}
			if !ran {
				continue
			}
		}
		if status, message, done := cp.deployOutcome(svc); done {
			cp.finishDeploy(ctx, svc, status, message)
			continue
		}
		if svc.Replicas > 1 && changed {
			cp.releaseReplicas(ctx, nodeID, svc)
		}
	}
	return unrecorded
}

// finishDeploy ends a pending deploy, rolling back a failed one. It reports
// whether it did.
func (cp *ControlPlane) finishDeploy(ctx context.Context, svc state.Service, status state.DeployStatus, message string) bool {
	number := svc.Deploy.Number
	// Before its deploy is settled: a rollback has the agent forget it.
	if output := cp.failedOutput(svc); status == state.DeployFailed && output != "" {
		if err := cp.store.SaveDeployOutput(ctx, svc.ID, number, output); err != nil {
			cp.log.Warn("keep the output of a failed deploy", "service", svc.Label(), "deploy", number, "err", err)
		}
	}
	out, err := cp.store.FinishDeploy(ctx, svc.ID, number, status, message, cp.now())
	if err != nil {
		cp.log.Warn("record deploy outcome", "service", svc.Label(), "deploy", number, "err", err)
		return false
	}
	if !out.Settled {
		return false
	}
	cp.emit(EventDeploy, svc.Project, svc.Environment, svc.Name)
	cp.deployCommitStatus(ctx, svc, number, status, message, out)
	cp.releaseWaiting(ctx)
	if status == state.DeploySucceeded {
		cp.kickCache()
		cp.log.Info("deploy succeeded", "service", svc.Label(), "deploy", number)
		return true
	}
	cp.log.Warn("deploy failed", "service", svc.Label(), "deploy", number, "reason", message)
	switch {
	case out.RolledBackTo != 0:
		cp.notify(out.Change)
		cp.auditSystem(ctx, "deploy.auto_rollback", svc.Project, svc.Environment, svc.Name,
			map[string]any{"failed_deploy": number, "to_deploy": out.RolledBackTo, "as_deploy": out.Service.Deploy.Number, "reason": message})
		cp.log.Info("service rolled back", "service", svc.Label(),
			"to_deploy", out.RolledBackTo, "as_deploy", out.Service.Deploy.Number)
	case out.RollbackError != "":
		cp.log.Warn("could not roll back", "service", svc.Label(), "err", out.RollbackError)
	}
	return true
}

// failedOutput is what the container that failed a service's latest deploy
// wrote, if its server said.
func (cp *ControlPlane) failedOutput(svc state.Service) string {
	for _, p := range svc.Placements() {
		st := cp.reports.workloads(p.NodeID)[svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName()]
		if st.GetFailedDeploy() == uint64(svc.Deploy.Number) && st.GetFailedOutput() != "" {
			return st.GetFailedOutput()
		}
	}
	return ""
}

// GetDeployOutput returns the end of what the container of a failed deploy
// wrote.
func (cp *ControlPlane) GetDeployOutput(ctx context.Context, project, env, name string, number int) (state.DeployOutput, error) {
	out, err := cp.store.GetDeployOutput(ctx, project, env, name, number)
	return out, storeErr(err)
}

// ListDeploys returns a service's deploy history, newest first.
func (cp *ControlPlane) ListDeploys(ctx context.Context, project, env, name string) ([]state.Deploy, error) {
	return cp.store.ListDeploys(ctx, project, env, name, maxDeploysListed)
}

// Rollback returns a service to the spec of deploy to, or of its newest
// succeeded deploy before the latest one if to is 0.
func (cp *ControlPlane) Rollback(ctx context.Context, project, env, name string, to int) (ServiceView, error) {
	svc, change, err := cp.store.Rollback(ctx, project, env, name, to, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("service rolled back", "service", svc.Label(),
		"to_deploy", svc.Deploy.RollbackOf, "as_deploy", svc.Deploy.Number)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}
