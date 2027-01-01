package controlplane

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// Git hosts deliver at the same time what happened one after the other: two
// pushes, a push to a pull request and its closing, the same push through a
// repository's webhook and the GitHub App. Handling one asks the host and then
// acts on the answer, which another could make untrue in between. So whatever
// builds the newest commit of a repository takes its turn.

// turnWait is how long somebody who saves or builds a service waits for the
// deliveries about its repository. Then it goes ahead: a git host that takes
// long to answer is no reason to refuse.
const turnWait = 5 * time.Second

// turns are who is busy with what, and who waits.
type turns struct {
	mu   sync.Mutex
	busy map[string]*turn
}

type turn struct {
	free  chan struct{} // holds one token while nobody is busy
	users int
}

// take waits until nobody else is busy with key, and returns how to let the
// next one. ok is false if that takes longer than ctx lasts.
func (t *turns) take(ctx context.Context, key string) (done func(), ok bool) {
	t.mu.Lock()
	if t.busy == nil {
		t.busy = map[string]*turn{}
	}
	at := t.busy[key]
	if at == nil {
		at = &turn{free: make(chan struct{}, 1)}
		at.free <- struct{}{}
		t.busy[key] = at
	}
	at.users++
	t.mu.Unlock()
	leave := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if at.users--; at.users == 0 {
			delete(t.busy, key)
		}
	}
	select {
	case <-at.free:
		return func() { at.free <- struct{}{}; leave() }, true
	case <-ctx.Done():
		leave()
		return func() {}, false
	}
}

// inTurnKey marks a context as of somebody whose turn it is. They take no
// other: two could wait for each other.
type inTurnKey struct{}

// inTurn waits for the turn to act on what a repository's branches are at, for
// as long as wait.
func (cp *ControlPlane) inTurn(ctx context.Context, repository string, wait time.Duration) (context.Context, func()) {
	if repository == "" || repository == state.UploadRepository || ctx.Value(inTurnKey{}) != nil {
		return ctx, func() {}
	}
	if g, err := (state.GitSource{Repository: repository}).Normalized(); err == nil {
		repository = g.Repository
	}
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	done, ok := cp.repoTurns.take(waiting, strings.ToLower(repository))
	if !ok {
		cp.log.Warn("another change from this repository takes long; going ahead", "repository", repository)
	}
	return context.WithValue(ctx, inTurnKey{}, true), done
}

// deliveryTurn is inTurn for a webhook delivery, which has the whole time for
// its questions once it is its turn.
func (cp *ControlPlane) deliveryTurn(ctx context.Context, repository string) (context.Context, func()) {
	ctx, done := cp.inTurn(ctx, repository, deliveryTimeout)
	ctx, cancel := hookContext(ctx)
	return ctx, func() { cancel(); done() }
}

// inOrder does things in the background, those with the same key in the order
// they were given.
type inOrder struct {
	mu   sync.Mutex
	todo map[string][]func()
}

func (o *inOrder) do(key string, f func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.todo == nil {
		o.todo = map[string][]func(){}
	}
	waiting, busy := o.todo[key]
	o.todo[key] = append(waiting, f)
	if !busy {
		go o.work(key)
	}
}

// tell tells a git host something in the background, after what was told before
// with the same key.
func (cp *ControlPlane) tell(key string, f func()) {
	cp.telling.do(key, func() { cp.pass(f) })
}

func (o *inOrder) work(key string) {
	for {
		o.mu.Lock()
		if len(o.todo[key]) == 0 {
			delete(o.todo, key)
			o.mu.Unlock()
			return
		}
		f := o.todo[key][0]
		o.todo[key] = o.todo[key][1:]
		o.mu.Unlock()
		f()
	}
}
