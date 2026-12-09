// Package reconcile drives slip-agent's control loop: compare the signed
// desired-state document from the control plane with what is running on the
// node, then act to converge them. The loop keeps running from its local state
// cache when the control plane is unreachable, so apps stay up.
package reconcile

import (
	"context"
	"time"
)

// DefaultInterval is how often the agent reconciles when nothing else
// triggers a pass.
const DefaultInterval = 10 * time.Second

// Reconciler makes one pass toward the desired state.
type Reconciler interface {
	Reconcile(ctx context.Context) error
}

// ReconcilerFunc adapts a function to the Reconciler interface.
type ReconcilerFunc func(ctx context.Context) error

// Reconcile calls f(ctx).
func (f ReconcilerFunc) Reconcile(ctx context.Context) error { return f(ctx) }

// Run calls r once straight away and then once every interval until ctx is
// done. A failed pass is passed to onErr (which may be nil) and does not stop
// the loop: the next pass retries. A non-positive interval means
// DefaultInterval.
func Run(ctx context.Context, interval time.Duration, r Reconciler, onErr func(error)) {
	RunTriggered(ctx, interval, nil, r, onErr)
}

// RunTriggered is Run with an extra pass whenever wake receives, such as
// when a new desired state arrives. A nil wake never fires.
func RunTriggered(ctx context.Context, interval time.Duration, wake <-chan struct{}, r Reconciler, onErr func(error)) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		err := r.Reconcile(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil && onErr != nil {
			onErr(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		}
	}
}
