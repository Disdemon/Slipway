package controlplane

import (
	"context"

	"github.com/Disdemon/DokForge/internal/state"
)

// LeftDatabases lists the deleted databases of an environment whose files are
// still on a server.
func (cp *ControlPlane) LeftDatabases(ctx context.Context, project, env string) ([]state.LeftDatabase, error) {
	list, err := cp.store.LeftDatabases(ctx, project, env)
	return list, storeErr(err)
}

// UseLeftDatabase makes a database on the files that a deleted one left.
func (cp *ControlPlane) UseLeftDatabase(ctx context.Context, project, env, id, name, node string) (ServiceView, error) {
	svc, change, err := cp.store.UseLeftDatabase(ctx, project, env, id, name, node, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
	cp.log.Info("database made on the files of a deleted one", "service", svc.Label(), "node_id", svc.NodeID)
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}
