package controlplane

import (
	"sync"
	"time"
)

// hub tracks which nodes have a desired-state stream open and wakes those
// streams when a node's state changes.
type hub struct {
	mu       sync.Mutex
	subs     map[string]map[*subscription]struct{}
	lastSeen map[string]time.Time
	// noPreDeploy marks the nodes whose agent, as it last connected, runs no
	// pre-deploy commands.
	noPreDeploy map[string]bool
	// noCronHold marks those whose agent does not hold cron runs back.
	noCronHold map[string]bool
	// noEdgeRules marks the nodes whose agent, as it last connected, applies
	// no domain rules or maintenance mode.
	noEdgeRules map[string]bool
	// noFiles marks the nodes whose agent writes no config files.
	noFiles map[string]bool
	// noReserve marks those whose agent reserves no memory or CPU.
	noReserve map[string]bool
	// noMoves marks those whose agent moves no services.
	noMoves map[string]bool
	// noSleep marks those whose agent puts nothing to sleep.
	noSleep map[string]bool
	// noLogins marks those whose agent pulls every image as anyone.
	noLogins map[string]bool
	// noEntrypoint marks those whose agent leaves out a service's entrypoint
	// and user.
	noEntrypoint map[string]bool
	// noOnce marks those whose agent would keep a service that runs once
	// running, and does not hold back one that waits for another.
	noOnce map[string]bool
	// noPaths marks those whose agent sends every path of a domain to its own
	// service.
	noPaths map[string]bool
	// noContainer marks those whose agent leaves out a service's container
	// settings.
	noContainer map[string]bool
	// noStopFirst marks those whose agent starts the new container of a
	// service that asks for the old one to stop first beside it.
	noStopFirst map[string]bool
	// noRestarts marks those whose agent keeps the containers of a service that
	// is restarted.
	noRestarts map[string]bool
	// noSites marks those whose agent would run the image of a website that
	// needs no container.
	noSites map[string]bool
	// traces marks those whose agent records what apps do for requests.
	traces map[string]bool
	// noTunnel marks those whose agent runs no tunnel.
	noTunnel map[string]bool
	// noCopies marks those whose agent cannot run a copy of a database.
	noCopies map[string]bool
	// since is when each connected node's connection began.
	since map[string]time.Time
}

type subscription struct {
	nodeID string
	// wake has room for one pending signal; more signals while one is pending
	// add nothing, because the stream rereads the whole state.
	wake chan struct{}
}

func newHub() *hub {
	return &hub{
		subs:         map[string]map[*subscription]struct{}{},
		lastSeen:     map[string]time.Time{},
		noPreDeploy:  map[string]bool{},
		noCronHold:   map[string]bool{},
		noEdgeRules:  map[string]bool{},
		noFiles:      map[string]bool{},
		noReserve:    map[string]bool{},
		noMoves:      map[string]bool{},
		noSleep:      map[string]bool{},
		noLogins:     map[string]bool{},
		noEntrypoint: map[string]bool{},
		noOnce:       map[string]bool{},
		noPaths:      map[string]bool{},
		noContainer:  map[string]bool{},
		noStopFirst:  map[string]bool{},
		noRestarts:   map[string]bool{},
		noSites:      map[string]bool{},
		traces:       map[string]bool{},
		noTunnel:     map[string]bool{},
		noCopies:     map[string]bool{},
		since:        map[string]time.Time{},
	}
}

func (h *hub) subscribe(nodeID string, now time.Time, preDeploy, cronHold, edgeRules, files, reservations, moves, sleep, logins, entrypoint, once bool) *subscription {
	sub := &subscription{nodeID: nodeID, wake: make(chan struct{}, 1)}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[nodeID] == nil {
		h.subs[nodeID] = map[*subscription]struct{}{}
	}
	if len(h.subs[nodeID]) == 0 {
		h.since[nodeID] = now
	}
	h.subs[nodeID][sub] = struct{}{}
	h.lastSeen[nodeID] = now
	h.noPreDeploy[nodeID] = !preDeploy
	h.noCronHold[nodeID] = !cronHold
	h.noEdgeRules[nodeID] = !edgeRules
	h.noFiles[nodeID] = !files
	h.noReserve[nodeID] = !reservations
	h.noMoves[nodeID] = !moves
	h.noSleep[nodeID] = !sleep
	h.noLogins[nodeID] = !logins
	h.noEntrypoint[nodeID] = !entrypoint
	h.noOnce[nodeID] = !once
	return sub
}

// lacksCronHold reports whether a node is connected with an agent that does
// not hold cron runs back.
func (h *hub) lacksCronHold(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noCronHold[nodeID]
}

// lacksPreDeploy reports whether a node is connected with an agent that runs
// no pre-deploy commands.
func (h *hub) lacksPreDeploy(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noPreDeploy[nodeID]
}

// lacksEdgeRules reports whether a node is connected with an agent that
// applies no domain rules or maintenance mode.
func (h *hub) lacksEdgeRules(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noEdgeRules[nodeID]
}

// lacksFiles reports whether a node is connected with an agent that writes
// no config files.
func (h *hub) lacksFiles(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noFiles[nodeID]
}

// lacksReservations reports whether a node is connected with an agent that
// reserves no memory or CPU.
func (h *hub) lacksReservations(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noReserve[nodeID]
}

// lacksEntrypoint reports whether a node is connected with an agent that
// leaves out a service's entrypoint and user.
func (h *hub) lacksEntrypoint(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noEntrypoint[nodeID]
}

// lacksOnce reports whether a node is connected with an agent that runs no
// service once and holds none back for another.
func (h *hub) lacksOnce(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noOnce[nodeID]
}

// appliesContainer records whether a node's agent applies a service's
// container settings.
func (h *hub) appliesContainer(nodeID string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noContainer[nodeID] = !ok
}

// lacksContainer reports whether a node is connected with an agent that
// leaves out a service's container settings.
func (h *hub) lacksContainer(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noContainer[nodeID]
}

// runsCopies records whether a node's agent can run one of the copies of a
// database with a second one.
func (h *hub) runsCopies(nodeID string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noCopies[nodeID] = !ok
}

// lacksCopies reports whether a node is connected with an agent that cannot.
func (h *hub) lacksCopies(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noCopies[nodeID]
}

// servesSites records whether a node's agent serves websites without a
// container.
func (h *hub) servesSites(nodeID string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noSites[nodeID] = !ok
}

// lacksSites reports whether a node is connected with an agent that would run
// such a website's image.
func (h *hub) lacksSites(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noSites[nodeID]
}

// recordsTraces records whether a node's agent records what apps do for
// requests.
func (h *hub) recordsTraces(nodeID string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.traces[nodeID] = ok
}

// lacksTraces reports whether a node is connected with an agent that does
// not.
func (h *hub) lacksTraces(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && !h.traces[nodeID]
}

// stopsFirst records whether a node's agent stops the old container of a
// service that asks for it before it starts the new one.
func (h *hub) stopsFirst(nodeID string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noStopFirst[nodeID] = !ok
}

// lacksStopFirst reports whether a node is connected with an agent that would
// run the two side by side.
func (h *hub) lacksStopFirst(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noStopFirst[nodeID]
}

// restarts records whether a node's agent makes new containers for a service
// that is restarted.
func (h *hub) restarts(nodeID string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noRestarts[nodeID] = !ok
}

// lacksRestarts reports whether a node is connected with an agent that would
// keep the ones it has.
func (h *hub) lacksRestarts(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noRestarts[nodeID]
}

// runsTunnel records whether a node's agent runs a tunnel.
func (h *hub) runsTunnel(nodeID string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noTunnel[nodeID] = !ok
}

// lacksTunnel reports whether a node is connected with an agent that runs no
// tunnel.
func (h *hub) lacksTunnel(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noTunnel[nodeID]
}

// servesPaths records whether a node's agent serves a domain's paths from
// other services.
func (h *hub) servesPaths(nodeID string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noPaths[nodeID] = !ok
}

// lacksPaths reports whether a node is connected with an agent that sends
// every path of a domain to its own service.
func (h *hub) lacksPaths(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noPaths[nodeID]
}

// lacksMoves reports whether a node is connected with an agent that cannot
// take part in moving a service.
func (h *hub) lacksMoves(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noMoves[nodeID]
}

// lacksSleep reports whether a node is connected with an agent that puts
// nothing to sleep.
func (h *hub) lacksSleep(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noSleep[nodeID]
}

// lacksLogins reports whether a node is connected with an agent that signs
// in to no registry.
func (h *hub) lacksLogins(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[nodeID]) > 0 && h.noLogins[nodeID]
}

// connectedSince is when a node that is connected connected.
func (h *hub) connectedSince(nodeID string) (time.Time, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.since[nodeID], len(h.subs[nodeID]) > 0
}

func (h *hub) unsubscribe(sub *subscription, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs[sub.nodeID], sub)
	if len(h.subs[sub.nodeID]) == 0 {
		delete(h.subs, sub.nodeID)
	}
	h.lastSeen[sub.nodeID] = now
}

func (h *hub) notify(nodeID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs[nodeID] {
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

// status reports whether a node has a stream open, and when it was last
// connected or disconnected (nil if never seen since slipd started).
func (h *hub) status(nodeID string) (bool, *time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	connected := len(h.subs[nodeID]) > 0
	seen, ok := h.lastSeen[nodeID]
	if !ok {
		return connected, nil
	}
	return connected, &seen
}
