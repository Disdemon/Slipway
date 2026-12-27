package api

import (
	"sync"
	"time"
)

// A search of stored logs has every server decompress files, and Viewers
// may search, so each member's are bounded.
const (
	searchesAtOnce = 2
	searchBurst    = 20
	searchEvery    = 2 * time.Second // one more search, after the burst
)

// searchLimiter bounds each member's log searches. Its zero value is ready.
type searchLimiter struct {
	mu      sync.Mutex
	members map[string]*memberSearches
}

type memberSearches struct {
	running int
	// spent is how much of the burst is used up, as of at.
	spent float64
	at    time.Time
}

// start reports whether the member may search now. If so, done must be
// called when the search ends; if not, wait says when to try again.
func (l *searchLimiter) start(member string, now time.Time) (done func(), wait time.Duration, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.members == nil {
		l.members = map[string]*memberSearches{}
	}
	m := l.members[member]
	if m == nil {
		m = &memberSearches{at: now}
		l.members[member] = m
	}
	m.spent = max(0, m.spent-float64(now.Sub(m.at))/float64(searchEvery))
	m.at = now
	if m.running >= searchesAtOnce {
		return nil, searchEvery, false
	}
	if over := m.spent + 1 - searchBurst; over > 0 {
		return nil, time.Duration(over * float64(searchEvery)), false
	}
	m.spent++
	m.running++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		m.running--
	}, 0, true
}
