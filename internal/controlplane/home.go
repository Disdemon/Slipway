package controlplane

import (
	"context"
	"fmt"
	"slices"

	"github.com/Disdemon/DokForge/internal/state"
)

const maxHomePanels = 100

var (
	homeKinds  = []string{"attention", "projects", "activity", "servers", "todo", "project", "app", "chart", "search"}
	homeCharts = []string{"", "requests", "response", "cpu", "memory", "network"}
	homeRanges = []string{"", "1h", "6h", "24h", "7d", "30d"}
)

// HomePanels is how Home is arranged for members who have not arranged theirs.
func (cp *ControlPlane) HomePanels(ctx context.Context) ([]state.HomePanel, error) {
	return cp.store.HomePanels(ctx)
}

// SetHomePanels changes that; none is the usual order.
func (cp *ControlPlane) SetHomePanels(ctx context.Context, panels []state.HomePanel) error {
	if len(panels) > maxHomePanels {
		return fmt.Errorf("%w: Home has at most %d panels", ErrInvalidArgument, maxHomePanels)
	}
	for _, p := range panels {
		switch {
		case !slices.Contains(homeKinds, p.Kind):
			return fmt.Errorf("%w: %q is not a kind of panel", ErrInvalidArgument, p.Kind)
		case !slices.Contains(homeCharts, p.Chart), !slices.Contains(homeRanges, p.Range):
			return fmt.Errorf("%w: there is no chart %q over %q", ErrInvalidArgument, p.Chart, p.Range)
		case (p.Kind == "search") != (p.Search != ""), len(p.Search) > 1000, p.Search != "" && p.Project == "":
			return fmt.Errorf("%w: a search of the logs needs a project and what to search for", ErrInvalidArgument)
		case p.X < 0, p.Y < 0, p.W < 1, p.X+p.W > 12, p.Y > 10000, p.Tall < 0, p.Tall > 1000:
			return fmt.Errorf("%w: a panel is outside the 12 columns, or too tall", ErrInvalidArgument)
		}
	}
	return cp.store.SetHomePanels(ctx, panels, cp.now())
}
