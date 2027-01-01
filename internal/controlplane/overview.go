package controlplane

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// The home page: all of a member's projects together. See
// docs/adr/0074-home-page.md.

const (
	// overviewEvents is how many events the home page has.
	overviewEvents = 12
	overviewHours  = 24
)

// ProjectRequests is a project's requests over the last day: in all, how
// many failed on the server, and both for each hour.
type ProjectRequests struct {
	Project  string   `json:"project"`
	Requests uint64   `json:"requests"`
	Failed   uint64   `json:"failed"`
	Counts   []uint64 `json:"counts"`
	Failures []uint64 `json:"failures"`
}

// Overview is what the home page shows beyond the services and servers.
type Overview struct {
	// Traffic has the projects that got requests, busiest first; the hours
	// of their counts end with the current one.
	Traffic []ProjectRequests `json:"traffic"`
	// Events is what changed and what broke lately, newest first.
	Events []state.TimelineEvent `json:"events"`
}

// Overview returns the last day of the projects a member can reach.
func (cp *ControlPlane) Overview(ctx context.Context, u state.User) (Overview, error) {
	out := Overview{Traffic: []ProjectRequests{}, Events: []state.TimelineEvent{}}
	projects, err := cp.store.ListProjects(ctx)
	if err != nil {
		return out, err
	}
	var names []string
	for _, p := range projects {
		if u.CanReach(p.Name) {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		return out, nil
	}
	events, err := cp.store.Timeline(ctx, state.TimelineFilter{Projects: names, Limit: overviewEvents})
	if err != nil {
		return out, err
	}
	if events != nil {
		out.Events = nameAlerts(events)
	}

	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return out, err
	}
	var workloads []string
	of := map[string]string{}
	for _, svc := range services {
		if !u.CanReach(svc.Project) {
			continue
		}
		for _, w := range workloadsOf(svc) {
			workloads = append(workloads, w)
			of[w] = svc.Project
		}
	}
	from := cp.now().UTC().Truncate(time.Hour).Add(-(overviewHours - 1) * time.Hour)
	samples, err := cp.store.Traffic(ctx, workloads, from, time.Hour)
	if err != nil {
		return out, err
	}
	byProject := map[string]*ProjectRequests{}
	for _, s := range samples {
		i := int(s.At.Sub(from) / time.Hour)
		if i < 0 || i >= overviewHours {
			continue
		}
		p := byProject[of[s.Workload]]
		if p == nil {
			p = &ProjectRequests{Project: of[s.Workload], Counts: make([]uint64, overviewHours), Failures: make([]uint64, overviewHours)}
			byProject[p.Project] = p
		}
		p.Requests += s.Counts.Requests()
		p.Failed += s.ServerErrors
		p.Counts[i] += s.Counts.Requests()
		p.Failures[i] += s.ServerErrors
	}
	for _, p := range byProject {
		out.Traffic = append(out.Traffic, *p)
	}
	slices.SortFunc(out.Traffic, func(a, b ProjectRequests) int {
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Project, b.Project))
	})
	return out, nil
}
