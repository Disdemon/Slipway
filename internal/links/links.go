// Package links counts what containers send each other, so that the map can
// show traffic between apps. See docs/adr/0102-traffic-between-apps.md.
package links

import (
	"net/netip"
	"sync"
)

// Pair is a container that sent something and the one it was for, by their
// addresses in the mesh.
type Pair struct{ From, To netip.Addr }

// Count is what one container sent another.
type Count struct {
	Bytes uint64
	// Opened is how many TCP connections From started to To.
	Opened uint64
}

// Mesh counts within a mesh whose range is only known once the server has
// joined it.
type Mesh struct {
	// Range returns the range of the mesh and the server's own block of it,
	// or "" before it has any.
	Range func() (mesh, node string)

	counter *Counter
	of      netip.Prefix
	err     error
}

// Take returns what was sent since the last Take, and the server's own block.
// Counting starts with the first one. An error stays until the agent starts
// again: what a kernel cannot do now it cannot do in a minute.
func (m *Mesh) Take() (map[Pair]Count, netip.Prefix, error) {
	all, own := m.Range()
	if all == "" {
		return nil, netip.Prefix{}, nil
	}
	mesh, err := netip.ParsePrefix(all)
	if err != nil {
		return nil, netip.Prefix{}, err
	}
	node, err := netip.ParsePrefix(own)
	if err != nil {
		return nil, netip.Prefix{}, err
	}
	if m.err == nil && (m.counter == nil || m.of != mesh) {
		if m.counter != nil {
			_ = m.counter.Close()
		}
		m.counter, m.err = NewCounter(mesh)
		m.of = mesh
	}
	if m.err != nil {
		return nil, node, m.err
	}
	counts, err := m.counter.Take()
	return counts, node, err
}

// source reads totals that only grow, except when a pair was forgotten and
// starts over.
type source interface {
	read() (map[Pair]Count, error)
	Close() error
}

// Counter counts what containers on this server send to addresses of the
// mesh.
type Counter struct {
	mu   sync.Mutex
	src  source
	last map[Pair]Count
}

// Take returns what was sent since the last Take.
func (c *Counter) Take() (map[Pair]Count, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, err := c.src.read()
	if err != nil {
		return nil, err
	}
	out := map[Pair]Count{}
	for p, n := range now {
		was := c.last[p]
		// The kernel forgets the pairs least used when there are too many.
		if n.Bytes < was.Bytes || n.Opened < was.Opened {
			was = Count{}
		}
		if d := (Count{n.Bytes - was.Bytes, n.Opened - was.Opened}); d != (Count{}) {
			out[p] = d
		}
	}
	c.last = now
	return out, nil
}

// Close stops counting.
func (c *Counter) Close() error { return c.src.Close() }
