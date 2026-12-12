package controlplane

import (
	"context"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/state"
)

// maxDeploysListed bounds one deploy history listing.
const maxDeploysListed = 100

// settleDeploys works out the outcome of pending deploys on a node from its
// status report. See docs/adr/0006-health-gated-deploys-and-rollback.md.
func (cp *ControlPlane) settleDeploys(ctx context.Context, nodeID string, req *agentv1.ReportStatusRequest) {
	pending, err := cp.store.PendingDeploys(ctx, nodeID)
	if err != nil {
		cp.log.Warn("look up pending deploys", "node_id", nodeID, "err", err)
		return
	}
	if len(pending) == 0 {
		return
	}
	reported := map[string]*agentv1.WorkloadStatus{}
	for _, w := range req.GetWorkloads() {
		reported[w.GetName()] = w
	}
	for _, svc := range pending {
		w := svc.Workload()
		st, ok := reported[w.Name]
		if !ok {
			continue
		}
		hash, number := w.Hash(), svc.Deploy.Number
		switch {
		case st.GetSpecHash() == hash && st.GetState() == agentv1.WorkloadState_WORKLOAD_STATE_RUNNING:
			cp.finishDeploy(ctx, svc, state.DeploySucceeded, "")
		case st.GetFailedSpecHash() == hash && st.GetFailedDeploy() == uint64(number):
			cp.finishDeploy(ctx, svc, state.DeployFailed, st.GetFailedMessage())
		}
	}
}

func (cp *ControlPlane) finishDeploy(ctx context.Context, svc state.Service, status state.DeployStatus, message string) {
	number := svc.Deploy.Number
	out, err := cp.store.FinishDeploy(ctx, svc.ID, number, status, message, cp.now())
	if err != nil {
		cp.log.Warn("record deploy outcome", "service", svc.Label(), "deploy", number, "err", err)
		return
	}
	if !out.Settled {
		return
	}
	cp.emit(EventDeploy, svc.Project, svc.Environment, svc.Name)
	cp.deployCommitStatus(ctx, svc, number, status, message, out)
	if status == state.DeploySucceeded {
		cp.log.Info("deploy succeeded", "service", svc.Label(), "deploy", number)
		return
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
