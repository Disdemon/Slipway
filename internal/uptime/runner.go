package uptime

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"
)

// ExchangeEvery is how often a runner sends its results and fetches its
// checks.
const ExchangeEvery = 15 * time.Second

// MaxPending bounds the results a runner keeps while slipd is away.
const MaxPending = 1000

// Runner runs the checks slipd gives it, each at its own interval, and
// sends the results back. Slipway's agents and probes each run one.
type Runner struct {
	Checker *Checker
	// Exchange sends results and returns the checks to run from now on.
	Exchange func(ctx context.Context, results []Result) ([]Check, error)
	Log      *slog.Logger
	// Every is how often to exchange; 0 is ExchangeEvery.
	Every time.Duration

	// noSpread runs new checks at once, for tests.
	noSpread bool

	mu      sync.Mutex
	pending []Result
	checks  map[int64]Check
	next    map[int64]time.Time
	running map[int64]bool
}

// Run exchanges and runs checks until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	every := r.Every
	if every <= 0 {
		every = ExchangeEvery
	}
	r.checks, r.next, r.running = map[int64]Check{}, map[int64]time.Time{}, map[int64]bool{}
	exchange := time.NewTicker(every)
	defer exchange.Stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	r.exchange(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-exchange.C:
			r.exchange(ctx)
		case now := <-tick.C:
			r.startDue(ctx, now)
		}
	}
}

func (r *Runner) exchange(ctx context.Context) {
	r.mu.Lock()
	sent := r.pending
	r.pending = nil
	r.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	checks, err := r.Exchange(cctx, sent)
	cancel()
	if err != nil {
		// Keep the results for the next exchange, newest first if too many.
		r.mu.Lock()
		r.pending = append(sent, r.pending...)
		if n := len(r.pending); n > MaxPending {
			r.pending = r.pending[n-MaxPending:]
		}
		r.mu.Unlock()
		if ctx.Err() == nil && r.Log != nil {
			r.Log.Debug("uptime: exchange with slipd", "err", err)
		}
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	keep := map[int64]Check{}
	for _, c := range checks {
		keep[c.ID] = c
		if _, ok := r.next[c.ID]; !ok {
			// Spread new checks over their first interval.
			r.next[c.ID] = time.Now()
			if !r.noSpread {
				r.next[c.ID] = r.next[c.ID].Add(time.Duration(rand.Int64N(int64(interval(c)))))
			}
		}
	}
	for id := range r.next {
		if _, ok := keep[id]; !ok {
			delete(r.next, id)
		}
	}
	r.checks = keep
}

func (r *Runner) startDue(ctx context.Context, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, c := range r.checks {
		if r.running[id] || now.Before(r.next[id]) {
			continue
		}
		r.running[id] = true
		r.next[id] = now.Add(interval(c))
		go func(c Check) {
			res := r.Checker.Run(ctx, c)
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(r.running, c.ID)
			if ctx.Err() != nil {
				return
			}
			r.pending = append(r.pending, res)
			if n := len(r.pending); n > MaxPending {
				r.pending = r.pending[n-MaxPending:]
			}
		}(c)
	}
}

func interval(c Check) time.Duration {
	if c.Interval < 30 {
		return 30 * time.Second
	}
	return time.Duration(c.Interval) * time.Second
}
