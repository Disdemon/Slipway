package controlplane

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Disdemon/Slipway/internal/state"
)

// RecordAudit adds an entry to the audit log (ADR-028), at now if it has
// no time. A failure is logged, not returned: what was done is done.
func (cp *ControlPlane) RecordAudit(ctx context.Context, e state.AuditEntry) {
	if e.At.IsZero() {
		e.At = cp.now()
	}
	// The request may be over; the entry should still be written.
	ctx = context.WithoutCancel(ctx)
	if _, err := cp.store.AppendAudit(ctx, e); err != nil {
		cp.log.Error("write audit entry", "action", e.Action, "err", err)
	}
}

// auditSystem records something slipd did on its own.
func (cp *ControlPlane) auditSystem(ctx context.Context, action, project, env, target string, details map[string]any) {
	raw, _ := json.Marshal(details)
	cp.RecordAudit(ctx, state.AuditEntry{ActorKind: state.ActorSystem, Actor: "slipd", Action: action,
		Project: project, Environment: env, Target: target, Details: raw})
}

// Audit lists audit entries, newest first.
func (cp *ControlPlane) Audit(ctx context.Context, f state.AuditFilter) ([]state.AuditEntry, error) {
	return cp.store.ListAudit(ctx, f)
}

// VerifyAudit checks the audit log's hash chain.
func (cp *ControlPlane) VerifyAudit(ctx context.Context) (state.AuditCheck, error) {
	return cp.store.VerifyAudit(ctx)
}

// AuditRetention is how many days audit entries are kept; 0 is for good.
func (cp *ControlPlane) AuditRetention(ctx context.Context) (int, error) {
	return cp.store.AuditRetention(ctx)
}

// SetAuditRetention sets how many days audit entries are kept.
func (cp *ControlPlane) SetAuditRetention(ctx context.Context, days int) error {
	if !state.ValidAuditRetention(days) {
		return fmt.Errorf("%w: keep audit entries for 7 to 3650 days, or 0 for good; not %d", ErrInvalidArgument, days)
	}
	return cp.store.SetAuditRetention(ctx, days)
}
