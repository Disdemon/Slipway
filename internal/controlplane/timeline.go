package controlplane

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// The project timeline and the markers on charts; see
// docs/adr/0043-project-timeline.md.

// Timeline returns what changed and what broke in a project, newest first.
func (cp *ControlPlane) Timeline(ctx context.Context, project string, f state.TimelineFilter) ([]state.TimelineEvent, error) {
	projects, err := cp.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(projects, func(p state.Project) bool { return p.Name == project }) {
		return nil, fmt.Errorf("project %s: %w", project, ErrNotFound)
	}
	f.Project, f.Projects, f.NodeID = project, nil, ""
	events, err := cp.store.Timeline(ctx, f)
	return nameAlerts(events), err
}

// nameAlerts titles each alert by its rule: "Service down: shop/web".
func nameAlerts(events []state.TimelineEvent) []state.TimelineEvent {
	for i, e := range events {
		if e.Kind != state.EventAlert || len(e.Changes) == 0 {
			continue
		}
		if j := slices.IndexFunc(AlertRules, func(r AlertRule) bool { return r.ID == e.Changes[0] }); j >= 0 {
			events[i].Title = AlertRules[j].Name + ": " + e.Title
		}
	}
	return events
}

// NodeTimeline returns what happened to a server and the services on it
// over a chart's range, for the markers on its charts.
func (cp *ControlPlane) NodeTimeline(ctx context.Context, id, rangeName string) ([]state.TimelineEvent, error) {
	if _, err := cp.store.GetNode(ctx, id); err != nil {
		return nil, storeErr(err)
	}
	r, err := metricsRange(rangeName)
	if err != nil {
		return nil, err
	}
	events, err := cp.store.Timeline(ctx, state.TimelineFilter{NodeID: id, Since: cp.now().Add(-r.Span), Limit: state.MaxTimeline})
	return nameAlerts(events), err
}

// SinceRange is when a chart's range starts, for the markers on a service's
// charts.
func (cp *ControlPlane) SinceRange(rangeName string) (time.Time, error) {
	r, err := metricsRange(rangeName)
	if err != nil {
		return time.Time{}, err
	}
	return cp.now().Add(-r.Span), nil
}
