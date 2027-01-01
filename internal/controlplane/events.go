package controlplane

import (
	"sync"
	"sync/atomic"
)

// Event kinds (ADR-008).
const (
	EventNode    = "node"
	EventProject = "project"
	EventService = "service"
	EventDeploy  = "deploy"
	EventBuild   = "build"
	// EventSettings is a change to DokForge's settings, such as GitHub.
	EventSettings = "settings"
)

// Event says that something changed, not what it changed to: a client
// fetches what it shows again. Project and Service, or Node, are set when
// they are known.
type Event struct {
	Kind        string `json:"kind"`
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Service     string `json:"service,omitempty"`
	Node        string `json:"node,omitempty"`
}

// Subscription receives events until it is closed.
type Subscription struct {
	C       <-chan Event
	c       chan Event
	dropped atomic.Bool
	b       *Broker
}

// Dropped reports, and clears, whether events were lost because the
// subscriber fell behind. Its client should fetch everything again.
func (s *Subscription) Dropped() bool { return s.dropped.Swap(false) }

// Close stops the subscription.
func (s *Subscription) Close() { s.b.remove(s) }

// Broker hands events to subscribers. A subscriber that falls behind loses
// events and is told so (Subscription.Dropped).
type Broker struct {
	mu   sync.Mutex
	subs map[*Subscription]struct{}
}

// NewBroker returns a broker with no subscribers.
func NewBroker() *Broker { return &Broker{subs: map[*Subscription]struct{}{}} }

// Subscribe adds a subscriber.
func (b *Broker) Subscribe() *Subscription {
	c := make(chan Event, 256)
	s := &Subscription{C: c, c: c, b: b}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

func (b *Broker) remove(s *Subscription) {
	b.mu.Lock()
	delete(b.subs, s)
	b.mu.Unlock()
}

// Publish sends an event to every subscriber.
func (b *Broker) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for s := range b.subs {
		select {
		case s.c <- e:
		default:
			s.dropped.Store(true)
		}
	}
}

// Subscribe returns a subscription to the control plane's events.
func (cp *ControlPlane) Subscribe() *Subscription { return cp.events.Subscribe() }

func (cp *ControlPlane) emit(kind, project, env, service string) {
	cp.events.Publish(Event{Kind: kind, Project: project, Environment: env, Service: service})
}

func (cp *ControlPlane) emitNode(kind, nodeID string) {
	cp.events.Publish(Event{Kind: kind, Node: nodeID})
}
