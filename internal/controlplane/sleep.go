package controlplane

import (
	"context"
	"errors"
	"fmt"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// Sleeping services: the server a service runs on stops it while nobody
// visits its domains, and wakes it for the next visitor. See
// docs/adr/0070-sleeping-apps.md.

// up reports whether a workload runs, or would for its next visitor.
func up(st *agentv1.WorkloadStatus) bool {
	s := st.GetState()
	return s == agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || s == agentv1.WorkloadState_WORKLOAD_STATE_ASLEEP
}

// ended reports whether a workload that runs once has, for its latest deploy.
func ended(st *agentv1.WorkloadStatus) bool {
	return st.GetState() == agentv1.WorkloadState_WORKLOAD_STATE_FINISHED
}

// cannotSleep says why a service does not sleep whatever its setting, or
// nothing.
func (cp *ControlPlane) cannotSleep(svc state.Service) string {
	if why := svc.CannotSleep(); why != "" {
		return why
	}
	if svc.NodeID != "" && cp.hub.lacksSleep(svc.NodeID) {
		return "its server runs an older DokForge agent; upgrade that first"
	}
	return ""
}

// SetSleep sets after how many minutes without a visitor a service sleeps, 0
// for never. Nothing is deployed.
func (cp *ControlPlane) SetSleep(ctx context.Context, project, env, name string, minutes int) (ServiceView, error) {
	if minutes != 0 {
		cur, err := cp.store.GetService(ctx, project, env, name)
		if err != nil {
			return ServiceView{}, storeErr(err)
		}
		if cur.NodeID != "" && cp.hub.lacksSleep(cur.NodeID) {
			return ServiceView{}, &invalidArgError{fmt.Errorf("server %s runs an agent too old to put services to sleep; upgrade it first",
				cp.serverName(ctx, cur.NodeID))}
		}
	}
	svc, change, err := cp.store.SetSleep(ctx, project, env, name, minutes, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info("sleep set", "service", svc.Label(), "after_minutes", minutes)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// WakeService wakes a sleeping service and returns once it answers. One that
// is awake stays as it is.
func (cp *ControlPlane) WakeService(ctx context.Context, project, env, name string) (ServiceView, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	if svc.NodeID == "" || cp.hub.lacksSleep(svc.NodeID) {
		return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
	}
	wait := time.Duration(svc.Spec.HealthTimeout())*time.Second + 15*time.Second
	rep, err := cp.requests.askWithin(ctx, svc.NodeID, &agentv1.WatchRequestsResponse{
		Request: &agentv1.WatchRequestsResponse_Wake{Wake: &agentv1.WakeRequest{Workload: svc.WorkloadName()}},
	}, wait)
	if err == nil && rep.GetError() != "" {
		err = errors.New(rep.GetError())
	}
	if errors.Is(err, ErrNodeOffline) {
		err = errors.New("its server is not connected; look at it under Servers")
	}
	if err != nil {
		return ServiceView{}, unavailableError{svc.Name + " did not wake: " + err.Error()}
	}
	cp.log.Info("service woken", "service", svc.Label())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}
