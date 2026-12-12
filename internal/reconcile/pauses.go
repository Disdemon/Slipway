package reconcile

import "sync"

// Pauses are the workloads something else on the node holds stopped for a
// while, such as a volume backup (docs/adr/0037-volume-backups.md): the
// reconciler leaves their containers alone until they are resumed. The zero
// value is ready to use, and a nil *Pauses pauses nothing.
type Pauses struct {
	mu     sync.Mutex
	reason map[string]string
}

// Pause holds a workload, saying why.
func (p *Pauses) Pause(workload, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reason == nil {
		p.reason = map[string]string{}
	}
	p.reason[workload] = reason
}

// Resume lets the reconciler look after a workload again.
func (p *Pauses) Resume(workload string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.reason, workload)
}

// Paused reports whether a workload is held, and why.
func (p *Pauses) Paused(workload string) (string, bool) {
	if p == nil {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.reason[workload]
	return r, ok
}
