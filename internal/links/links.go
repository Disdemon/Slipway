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
