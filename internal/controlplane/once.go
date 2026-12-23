package controlplane

import (
	"context"
	"fmt"

	"github.com/Disdemon/Slipway/internal/state"
)

// Services that wait for the deploys of others, such as an app for the
// service that fills its database: their servers are told to hold the new
// version back, and told again once there is nothing left to wait for. See
// docs/adr/0078-services-that-run-once.md.

// releaseWaiting tells the servers of pending deploys that name others to
// wait for, when what they wait for is not what this slipd last told them. It
// runs after each deploy and build, and every so often for whatever else ends
// a wait, such as a service being deleted.
func (cp *ControlPlane) releaseWaiting(ctx context.Context) {
	services, err := cp.store.WaitingDeploys(ctx)
	if err != nil {
		cp.log.Warn("list the deploys that wait for others", "err", err)
		return
	}
	cp.waitsMu.Lock()
	told := map[string]string{}
	var tell []state.Service
	for _, svc := range services {
		now := fmt.Sprintf("%d %s", svc.Deploy.Number, svc.WaitingFor())
		if cp.waits[svc.ID] != now {
			tell = append(tell, svc)
		}
		told[svc.ID] = now
	}
	cp.waits = told
	cp.waitsMu.Unlock()
	for _, svc := range tell {
		cp.notifyReplicaNodes(ctx, svc)
		cp.emit(EventDeploy, svc.Project, svc.Environment, svc.Name)
	}
}

// checkWaitFor refuses to wait for a service that is not there.
func (cp *ControlPlane) checkWaitFor(ctx context.Context, project, env string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	services, err := cp.environmentServices(ctx, project, env)
	if err != nil {
		return storeErr(err)
	}
	there := map[string]bool{}
	for _, s := range services {
		there[s.Name] = true
	}
	for _, n := range names {
		if !there[n] {
			return invalidArg("%s has no service %s to wait for", envLabel(project, env), n)
		}
	}
	return nil
}
