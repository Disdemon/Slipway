package controlplane

import (
	"context"

	"github.com/Disdemon/DokForge/internal/state"
)

// Prefs returns how a member likes the dashboard to look.
func (cp *ControlPlane) Prefs(ctx context.Context, userID string) (state.Prefs, error) {
	return cp.store.Prefs(ctx, userID)
}

// ChangePrefs sets the preferences named, and removes those that are null.
func (cp *ControlPlane) ChangePrefs(ctx context.Context, userID string, change state.Prefs) (state.Prefs, error) {
	return cp.store.ChangePrefs(ctx, userID, change)
}
