package controlplane

import (
	"context"
	"fmt"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// What is wrong between dokd and a server that still seems to work: a clock
// that is off, and a desired state too large to send. See
// docs/adr/0126-servers-that-restart-run-long-or-run-busy.md.

const (
	// ClockOff is how far a server's clock may be from dokd's. Less than
	// that does no harm, and is partly the time a message takes.
	ClockOff = time.Minute
	// clockFresh is how long a reading counts: servers send one a minute.
	clockFresh = 5 * time.Minute

	// defaultStateBytes is what an agent takes that does not say how much:
	// gRPC's own limit.
	defaultStateBytes = 4 << 20
	// stateMargin is left for what wraps the document.
	stateMargin = 64 << 10
)

type nodeTroubles struct {
	mu     sync.Mutex
	clocks map[string]clockReading
	// large is the size of the desired state that was too large to send.
	large map[string]int64
}

type clockReading struct {
	ahead time.Duration
	at    time.Time
}

func newNodeTroubles() *nodeTroubles {
	return &nodeTroubles{clocks: map[string]clockReading{}, large: map[string]int64{}}
}

// readClock records a node's clock, and returns how far it is ahead, or 0 if
// it is right. changed says that it went wrong or right.
func (t *nodeTroubles) readClock(nodeID string, clock, now time.Time) (ahead time.Duration, changed bool) {
	before := t.clockAhead(nodeID, now)
	t.mu.Lock()
	t.clocks[nodeID] = clockReading{ahead: clock.Sub(now), at: now}
	t.mu.Unlock()
	ahead = t.clockAhead(nodeID, now)
	return ahead, (before == 0) != (ahead == 0)
}

// clockAhead is how far a node's clock is ahead of dokd's, negative if it is
// behind, or 0 if it is right or not known.
func (t *nodeTroubles) clockAhead(nodeID string, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.clocks[nodeID]
	if !ok || now.Sub(r.at) > clockFresh || r.ahead.Abs() < ClockOff {
		return 0
	}
	return r.ahead
}

// setLarge records the size of a desired state that cannot be sent, or 0 when
// it can. It reports whether that changed.
func (t *nodeTroubles) setLarge(nodeID string, size int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	before := t.large[nodeID]
	if size == 0 {
		delete(t.large, nodeID)
	} else {
		t.large[nodeID] = size
	}
	return before != size
}

func (t *nodeTroubles) tooLarge(nodeID string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.large[nodeID]
}

func (t *nodeTroubles) forget(nodeID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.clocks, nodeID)
	delete(t.large, nodeID)
}

// clockText says how far a clock is off.
func clockText(ahead time.Duration) string {
	how := "ahead"
	if ahead < 0 {
		how = "behind"
	}
	d := ahead.Abs()
	switch {
	case d >= 48*time.Hour:
		return count(int(d/(24*time.Hour)), "day") + " " + how
	case d >= 2*time.Hour:
		return count(int(d/time.Hour), "hour") + " " + how
	}
	return count(int(d/time.Minute), "minute") + " " + how
}

// stateLimit is the largest desired state to send to an agent.
func stateLimit(req *agentv1.WatchDesiredStateRequest) int {
	if n := int(req.GetMaxStateBytes()); n > stateMargin {
		return n - stateMargin
	}
	return defaultStateBytes - stateMargin
}

// refuseTooLarge fails the newest pending deploy on a server whose desired
// state is too large for its agent, so that it rolls back and the rest gets
// through. It reports whether there was one to fail.
func (cp *ControlPlane) refuseTooLarge(ctx context.Context, nodeID string, services []state.Service, size, limit int) bool {
	var newest *state.Service
	var since time.Time
	for i, svc := range services {
		if svc.Deploy.Status != state.DeployPending {
			continue
		}
		d, err := cp.store.GetDeploy(ctx, svc.Project, svc.Environment, svc.Name, svc.Deploy.Number)
		if err == nil && (newest == nil || d.CreatedAt.After(since)) {
			newest, since = &services[i], d.CreatedAt
		}
	}
	if newest == nil {
		return false
	}
	msg := fmt.Sprintf("the settings of all services on server %s come to %s with this, more than the %s it can take; "+
		"make config files or variables smaller, or move a service to another server", cp.serverName(ctx, nodeID), sizeText(int64(size)), sizeText(int64(limit)))
	if limit < defaultStateBytes {
		msg += ". Once DokForge is upgraded on that server, it takes more"
	}
	if !cp.finishDeploy(ctx, *newest, state.DeployFailed, msg) {
		return false
	}
	cp.notifyReplicaNodes(ctx, *newest)
	return true
}
