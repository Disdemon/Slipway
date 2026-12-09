package reconcile

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func runAsync(t *testing.T, ctx context.Context, r Reconciler, onErr func(error)) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		Run(ctx, time.Millisecond, r, onErr)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the context was cancelled")
	}
}

func TestRunStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var passes atomic.Int32
	runAsync(t, ctx, ReconcilerFunc(func(context.Context) error {
		if passes.Add(1) == 3 {
			cancel()
		}
		return nil
	}), nil)

	if got := passes.Load(); got != 3 {
		t.Fatalf("passes = %d, want 3", got)
	}
}

func TestRunKeepsGoingAfterErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	boom := errors.New("boom")
	var passes, reported atomic.Int32
	runAsync(t, ctx, ReconcilerFunc(func(context.Context) error {
		if passes.Add(1) == 3 {
			cancel()
			return boom // returned after cancel: must not be reported
		}
		return boom
	}), func(err error) {
		if !errors.Is(err, boom) {
			t.Errorf("onErr got %v, want boom", err)
		}
		reported.Add(1)
	})

	if got := reported.Load(); got != 2 {
		t.Fatalf("reported = %d, want 2", got)
	}
}
