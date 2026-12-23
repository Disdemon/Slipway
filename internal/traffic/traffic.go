// Package traffic counts the requests an edge proxy takes for each workload.
// See docs/adr/0073-traffic.md.
package traffic

import (
	"math"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
)

// Bounds are the upper ends of the response time buckets, in milliseconds.
// Servers and slipd of different versions add up each other's counts, so
// these never change.
var Bounds = [...]float64{1, 2, 5, 10, 20, 35, 50, 75, 100, 150, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000, 10_000, 30_000}

// Buckets is how many counts there are: one for each bound, and one for what
// took longer.
const Buckets = len(Bounds) + 1

// Counts are requests by how they were answered.
type Counts struct {
	OK, Redirects, ClientErrors, ServerErrors uint64
	Bytes                                     uint64
	Latency                                   [Buckets]uint64
}

// switchingProtocols is the status of a WebSocket.
const switchingProtocols = 101

// Add counts one request.
func (c *Counts) Add(status int, ms float64, bytes int64) {
	switch {
	case status >= 500:
		c.ServerErrors++
	case status >= 400 || status == 0:
		// Status 0 is a visitor who left before the answer.
		c.ClientErrors++
	case status >= 300:
		c.Redirects++
	default:
		c.OK++
	}
	c.Bytes += uint64(max(bytes, 0))
	// A WebSocket lasts as long as the visit: not a response time.
	if status == switchingProtocols {
		return
	}
	i := 0
	for i < len(Bounds) && ms > Bounds[i] {
		i++
	}
	c.Latency[i]++
}

// Merge adds other's counts.
func (c *Counts) Merge(other Counts) {
	c.OK += other.OK
	c.Redirects += other.Redirects
	c.ClientErrors += other.ClientErrors
	c.ServerErrors += other.ServerErrors
	c.Bytes += other.Bytes
	for i, n := range other.Latency {
		c.Latency[i] += n
	}
}

// Requests is how many there were.
func (c Counts) Requests() uint64 { return c.OK + c.Redirects + c.ClientErrors + c.ServerErrors }

// Quantile estimates the response time, in milliseconds, that a share q of
// the requests did not exceed; 0 when none was timed. Those past the last
// bound count as the last bound.
func (c Counts) Quantile(q float64) float64 {
	var total uint64
	for _, n := range c.Latency {
		total += n
	}
	if total == 0 {
		return 0
	}
	rank, seen := q*float64(total), 0.0
	for i, n := range c.Latency {
		if n == 0 {
			continue
		}
		if seen+float64(n) >= rank {
			if i == len(Bounds) {
				break
			}
			low := 0.0
			if i > 0 {
				low = Bounds[i-1]
			}
			return low + (Bounds[i]-low)*(rank-seen)/float64(n)
		}
		seen += float64(n)
	}
	return Bounds[len(Bounds)-1]
}

// Proto returns the counts as they are sent.
func (c Counts) Proto() *agentv1.RequestCounts {
	last := 0
	for i, n := range c.Latency {
		if n > 0 {
			last = i + 1
		}
	}
	return &agentv1.RequestCounts{Ok: c.OK, Redirects: c.Redirects, ClientErrors: c.ClientErrors,
		ServerErrors: c.ServerErrors, Bytes: c.Bytes, Latency: append([]uint64(nil), c.Latency[:last]...)}
}

// The most slipd takes a server's word for, so that sums stay within what
// Postgres stores.
const (
	maxCount = 1e9
	maxBytes = 1e14
)

// FromProto reads counts a server sent.
func FromProto(p *agentv1.RequestCounts) Counts {
	n := func(v uint64) uint64 { return min(v, maxCount) }
	c := Counts{OK: n(p.GetOk()), Redirects: n(p.GetRedirects()), ClientErrors: n(p.GetClientErrors()),
		ServerErrors: n(p.GetServerErrors()), Bytes: min(p.GetBytes(), maxBytes)}
	for i, v := range p.GetLatency() {
		c.Latency[min(i, Buckets-1)] += n(v)
	}
	return c
}

// maxAge is how old a request may be to be counted: slipd takes no older
// minutes.
const maxAge = 2 * time.Hour

// Meter counts requests by workload and minute until they are sent.
type Meter struct {
	Now func() time.Time

	mu      sync.Mutex
	minutes map[int64]map[string]*Counts
	taken   int64 // the newest minute given out
}

// Count adds a request that was answered at a time.
func (m *Meter) Count(workload string, at time.Time, status int, ms float64, bytes int64) {
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	if now().Sub(at) > maxAge {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	minute := at.Truncate(time.Minute).Unix()
	// A minute is sent once: a request read late counts in the next one.
	if minute <= m.taken {
		minute = m.taken + 60
	}
	if m.minutes == nil {
		m.minutes = map[int64]map[string]*Counts{}
	}
	w := m.minutes[minute]
	if w == nil {
		w = map[string]*Counts{}
		m.minutes[minute] = w
	}
	c := w[workload]
	if c == nil {
		c = &Counts{}
		w[workload] = c
	}
	c.Add(status, ms, bytes)
}

// Take returns and forgets the minutes up to and including one, by their
// start in Unix seconds.
func (m *Meter) Take(through int64) map[int64]map[string]*Counts {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[int64]map[string]*Counts{}
	for minute, w := range m.minutes {
		if minute <= through {
			out[minute] = w
			delete(m.minutes, minute)
		}
	}
	m.taken = max(m.taken, through)
	return out
}

// maxPath is the longest path a page has.
const maxPath = 150

// Page returns the page a path is of: parts that are numbers or IDs become
// :id, so that /orders/17 and /orders/18 count as one.
func Page(path string) string {
	if path == "" {
		return "/"
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if isID(p) {
			parts[i] = ":id"
		}
	}
	path = strings.Join(parts, "/")
	if len(path) > maxPath {
		path = strings.ToValidUTF8(path[:maxPath], "") + "…"
	}
	return path
}

// isID reports whether a part of a path is a number, a UUID or a long run of
// hexadecimal or of letters mixed with digits.
func isID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	digits, hex, letters, dashes := 0, 0, 0, 0
	for _, c := range []byte(s) {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F':
			hex++
		case c >= 'g' && c <= 'z' || c >= 'G' && c <= 'Z':
			letters++
		case c == '-' || c == '_':
			dashes++
		default:
			return false
		}
	}
	switch {
	case digits == len(s):
		return true
	case letters == 0 && digits > 0 && digits+hex >= 12 && dashes <= 4:
		return true // a UUID, a hash or an object ID
	}
	// Such as cm4x8k2pq0001l508 or 01JF8Z3M6T: long, and digits all over.
	return dashes == 0 && len(s) >= 16 && float64(digits) >= math.Ceil(float64(len(s))/5)
}
