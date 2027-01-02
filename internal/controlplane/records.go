package controlplane

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// All of a member's projects in one list. See docs/adr/0099-everything.md.

// reachableProjects names the projects a member can reach: only the one
// asked for, if one is.
func (cp *ControlPlane) reachableProjects(ctx context.Context, u state.User, project string) ([]string, error) {
	projects, err := cp.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, p := range projects {
		if u.CanReach(p.Name) && (project == "" || project == p.Name) {
			names = append(names, p.Name)
		}
	}
	return names, nil
}

// DeployRecords returns the deploys of the projects a member can reach, or
// of one of them, newest first.
func (cp *ControlPlane) DeployRecords(ctx context.Context, u state.User, project string, f state.RecordFilter) ([]state.DeployRecord, error) {
	var err error
	if f.Projects, err = cp.reachableProjects(ctx, u, project); err != nil || len(f.Projects) == 0 {
		return []state.DeployRecord{}, err
	}
	return cp.store.DeployRecords(ctx, f)
}

// BackupRecords returns the backups, restores and drills of the projects a
// member can reach, or of one of them, newest first.
func (cp *ControlPlane) BackupRecords(ctx context.Context, u state.User, project string, f state.RecordFilter) ([]state.BackupRecord, error) {
	var err error
	if f.Projects, err = cp.reachableProjects(ctx, u, project); err != nil || len(f.Projects) == 0 {
		return []state.BackupRecord{}, err
	}
	return cp.store.BackupRecords(ctx, f)
}

// NewestBackups returns the newest backup that succeeded and the newest that
// failed of every service of the projects a member can reach.
func (cp *ControlPlane) NewestBackups(ctx context.Context, u state.User) ([]state.BackupRecord, error) {
	names, err := cp.reachableProjects(ctx, u, "")
	if err != nil || len(names) == 0 {
		return []state.BackupRecord{}, err
	}
	return cp.store.NewestBackups(ctx, names)
}

// requestsWindow is how long Requests looks back for what a service gets
// now.
const requestsWindow = 5 * time.Minute

// RequestsNow is how many requests a service gets a minute, and the share of
// them that fails on the server, from 0 to 1.
type RequestsNow struct {
	ServiceID string  `json:"service_id"`
	PerMinute float64 `json:"per_minute"`
	Failing   float64 `json:"failing"`
}

// RequestsNow returns the services a member can reach that get requests.
func (cp *ControlPlane) RequestsNow(ctx context.Context, u state.User) ([]RequestsNow, error) {
	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return nil, err
	}
	of := map[string]string{}
	for _, svc := range services {
		if u.CanReach(svc.Project) {
			for _, w := range workloadsOf(svc) {
				of[w] = svc.ID
			}
		}
	}
	// The newest minutes are still on their way.
	until := cp.now().UTC().Add(-time.Minute - trafficDelay).Truncate(time.Minute)
	from := until.Add(-requestsWindow)
	recent, err := cp.store.RecentRequests(ctx, from)
	if err != nil {
		return nil, err
	}
	type sums struct{ requests, failed int64 }
	byService := map[string]*sums{}
	for _, r := range recent {
		id := of[r.Workload]
		if id == "" || !r.At.Before(until) {
			continue
		}
		if byService[id] == nil {
			byService[id] = &sums{}
		}
		byService[id].requests += r.Requests
		byService[id].failed += r.Failed
	}
	out := []RequestsNow{}
	for id, n := range byService {
		if n.requests > 0 {
			out = append(out, RequestsNow{ServiceID: id, PerMinute: float64(n.requests) / requestsWindow.Minutes(), Failing: float64(n.failed) / float64(n.requests)})
		}
	}
	slices.SortFunc(out, func(a, b RequestsNow) int { return cmp.Compare(a.ServiceID, b.ServiceID) })
	return out, nil
}
