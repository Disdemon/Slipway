package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// How the agent looks after containers that already serve. See
// docs/adr/0058-recovery.md.
const (
	// A container that crashes CrashLimit times within CrashWindow is
	// stopped for CrashPause, then tried again. After that it gets
	// CrashRetries more crashes before the next pause.
	CrashLimit   = 15
	CrashRetries = 8
	CrashWindow  = 15 * time.Minute
	CrashPause   = 5 * time.Minute
	// crashOver is how long it must then run to count as recovered.
	crashOver = 2 * time.Minute

	// watchTick is how often containers that do not answer are checked, and
	// HealthInterval how often the ones that do.
	watchTick      = 10 * time.Second
	HealthInterval = 30 * time.Second
	// FrozenAfter is how long a container may give no answer before it is
	// restarted, over at least frozenChecks checks.
	FrozenAfter  = time.Minute
	frozenChecks = 3
	// RestartGap keeps restarts on one server apart: when many apps stop
	// answering at once, the server is more likely to be the reason.
	RestartGap = time.Minute
	// MaxHealthRestarts is how many times in a row a container that does
	// not answer afterwards is restarted before it is left as it is.
	MaxHealthRestarts = 5
	// liveProbeTimeout is longer than a rollout's: a busy app is not frozen.
	liveProbeTimeout = 10 * time.Second
	probesAtOnce     = 8
	// eventsKept is how far back the agent looks at Docker's events when it
	// starts.
	eventsKept = time.Hour
	// oomGap is how far apart Docker may report that a container ran out of
	// memory and that it exited because of it.
	oomGap = 5 * time.Second
	// killGap is how long after a signal an exit counts as asked for.
	killGap = 2 * time.Minute
)

// WatchDocker is what a Watch asks Docker; *docker.Client implements it.
type WatchDocker interface {
	InspectContainer(ctx context.Context, id string) (docker.ContainerDetails, error)
	ContainerEvents(ctx context.Context, label string, actions []string, since time.Time, fn func(docker.Event)) error
}

// Watch follows the containers that serve: why they exit, and whether they
// still answer. It only decides; Workloads stops and starts containers in
// its passes, so a restart never crosses a rollout. A nil *Watch does
// nothing.
type Watch struct {
	Docker WatchDocker
	NodeID string
	Log    *slog.Logger
	// Probe checks a container; HTTPProbe by default.
	Probe func(context.Context, ProbeTarget) error
	// Wake, if set, runs a reconcile pass soon.
	Wake func()
	Now  func() time.Time

	mu      sync.Mutex
	watched map[string]*watched // by container ID
	targets map[string]target   // by workload
	// restarted is when the watch last restarted any container.
	restarted time.Time
	// lastEvent is the newest event handled.
	lastEvent time.Time
}

// target is a serving container to check.
type target struct {
	container string
	check     probeSpec
	network   string
	// grace is how long it gets to answer after it starts.
	grace time.Duration
	alone bool // report, but do not restart
}

// watched is what is known about one container.
type watched struct {
	touched time.Time

	killed   time.Time // when it was last told to stop
	exited   time.Time // its last exit nobody asked for
	exitCode int
	oomAt    time.Time // when a process in it last ran out of memory
	oomExit  bool      // its last exit was because of that
	crashes  []time.Time
	paused   time.Time // until when it is stopped for crashing
	retried  time.Time // when it was last tried again after a pause

	next     time.Time // when to check it next
	answered bool      // it has answered since it started
	failing  time.Time // since when it has not answered
	fails    int
	lastErr  string
	frozen   bool // to be restarted
	unfroze  time.Time
	restarts int // for not answering, since it last answered
	gaveUp   bool
}

func (w *Watch) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// get returns what is known about a container. Call with w.mu held.
func (w *Watch) get(id string) *watched {
	if w.watched == nil {
		w.watched = map[string]*watched{}
	}
	c := w.watched[id]
	if c == nil {
		c = &watched{}
		w.watched[id] = c
	}
	c.touched = w.now()
	return c
}

func (w *Watch) wake() {
	if w.Wake != nil {
		w.Wake()
	}
}

// Run follows Docker's events and checks containers until ctx ends.
func (w *Watch) Run(ctx context.Context) {
	go w.follow(ctx)
	t := time.NewTicker(watchTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Check(ctx)
		}
	}
}

func (w *Watch) follow(ctx context.Context) {
	w.mu.Lock()
	w.lastEvent = w.now().Add(-eventsKept)
	w.mu.Unlock()
	for ctx.Err() == nil {
		w.mu.Lock()
		since := w.lastEvent
		w.mu.Unlock()
		err := w.Docker.ContainerEvents(ctx, LabelNode+"="+w.NodeID, []string{"die", "oom", "kill", "start"}, since, w.handle)
		if err != nil && ctx.Err() == nil {
			w.Log.Debug("follow docker events", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// handle takes in one event. Docker repeats those of the second a
// connection starts from.
func (w *Watch) handle(e docker.Event) {
	if e.Attributes[LabelWorkload] == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !e.At.After(w.lastEvent) {
		return
	}
	w.lastEvent = e.At
	c := w.get(e.ID)
	switch e.Action {
	case "start":
		c.killed = time.Time{}
		c.fresh()
	case "kill":
		switch e.Attributes["signal"] {
		case "1", "10", "12": // HUP, USR1 and USR2 tell an app to do something
		default:
			c.killed = e.At
		}
	case "oom":
		c.oomAt = e.At
		// Reported after the exit it caused.
		if !c.exited.IsZero() && e.At.Sub(c.exited) < oomGap {
			c.oomExit = true
		}
	case "die":
		if !c.killed.IsZero() && e.At.Sub(c.killed) < killGap {
			c.killed = time.Time{}
			return
		}
		code, _ := strconv.Atoi(e.Attributes["exitCode"])
		c.exited, c.exitCode = e.At, code
		c.oomExit = !c.oomAt.IsZero() && e.At.Sub(c.oomAt) < oomGap
		if code != 0 {
			c.crashes = append(c.crashes, e.At)
			if c.looping(w.now()) {
				w.wake()
			}
		}
	}
}

// fresh forgets how the container answered, as it has just started.
func (c *watched) fresh() {
	c.answered, c.failing, c.fails, c.frozen, c.lastErr = false, time.Time{}, 0, false, ""
}

// looping reports whether the container crashed too often lately.
func (c *watched) looping(now time.Time) bool {
	i := 0
	for i < len(c.crashes) && now.Sub(c.crashes[i]) > CrashWindow {
		i++
	}
	c.crashes = c.crashes[i:]
	if now.Sub(c.retried) < CrashWindow {
		return len(c.crashes) >= CrashRetries
	}
	return len(c.crashes) >= CrashLimit
}

// step is what a pass should do with a serving container.
type step int

const (
	stepNone    step = iota
	stepPause        // stop it: it crashes too often
	stepHold         // leave it stopped for now
	stepRestart      // it does not answer
)

// next says what to do with a container that has the desired spec.
func (w *Watch) next(id string, running, alone bool) step {
	if w == nil {
		return stepNone
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	c, now := w.get(id), w.now()
	if !c.paused.IsZero() {
		if !running && now.Before(c.paused) && !alone {
			return stepHold
		}
		// Its time is up, or someone started it.
		c.paused, c.crashes, c.retried = time.Time{}, nil, now
		return stepNone
	}
	switch {
	case alone:
		return stepNone
	case c.looping(now):
		return stepPause
	case running && c.frozen:
		return stepRestart
	}
	return stepNone
}

// pausedNow records that a container was stopped for crashing.
func (w *Watch) pausedNow(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.get(id).paused = w.now().Add(CrashPause)
}

// restartedNow records that a container was restarted for not answering.
func (w *Watch) restartedNow(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.get(id)
	c.fresh()
	c.restarts++
	c.unfroze, w.restarted = w.now(), w.now()
}

// serve has the workload's container checked from now on, and unserve stops
// that, such as while it is replaced. Only pages are: a port takes connections
// even when the app behind it is stuck, and some databases shut out a
// neighbour that connects without a word.
func (w *Watch) serve(spec workload.Spec, id, network string, r route) {
	if w == nil {
		return
	}
	check, err := probeFor(spec, r)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil || check.path == "" {
		delete(w.targets, spec.Name)
		return
	}
	if w.targets == nil {
		w.targets = map[string]target{}
	}
	w.targets[spec.Name] = target{container: id, check: check, network: network,
		grace: time.Duration(spec.HealthTimeout()) * time.Second, alone: spec.LeftAlone()}
}

func (w *Watch) unserve(name string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.targets, name)
}

// tidy forgets workloads and containers that are gone.
func (w *Watch) tidy(wanted map[string]bool, existing []docker.Container) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for name := range w.targets {
		if !wanted[name] {
			delete(w.targets, name)
		}
	}
	have := map[string]bool{}
	for _, c := range existing {
		have[c.ID] = true
	}
	for id, c := range w.watched {
		// One made since the list was read is not in it.
		if !have[id] && w.now().Sub(c.touched) > 10*time.Minute {
			delete(w.watched, id)
		}
	}
}

// Check asks the serving containers that are due whether they still answer.
func (w *Watch) Check(ctx context.Context) {
	w.mu.Lock()
	due := map[string]target{}
	for name, t := range w.targets {
		if c := w.get(t.container); !w.now().Before(c.next) {
			due[name] = t
		}
	}
	w.mu.Unlock()

	var wg sync.WaitGroup
	slots := make(chan struct{}, probesAtOnce)
	for _, t := range due {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			w.checkOne(ctx, t)
		}()
	}
	wg.Wait()
	if ctx.Err() == nil {
		w.judge()
	}
}

func (w *Watch) checkOne(ctx context.Context, t target) {
	d, err := w.Docker.InspectContainer(ctx, t.container)
	if err != nil || !d.State.Running || d.State.Restarting {
		return // gone or down, which is not for this to judge
	}
	ip := d.IP(t.network)
	if ip == "" {
		return
	}
	probe := w.Probe
	if probe == nil {
		probe = HTTPProbe
	}
	err = probe(ctx, ProbeTarget{
		Address: net.JoinHostPort(ip, strconv.Itoa(t.check.port)),
		Path:    t.check.path,
		Host:    t.check.host,
		Strict:  t.check.strict,
		Timeout: liveProbeTimeout,
	})
	if ctx.Err() != nil {
		return
	}
	// Only a page someone chose says how the app is. Without one, any
	// answer, an error too, shows that it is not frozen.
	if answer := (*badAnswer)(nil); !t.check.strict && errors.As(err, &answer) {
		err = nil
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	c, now := w.get(t.container), w.now()
	if err == nil {
		c.fresh()
		c.answered, c.restarts, c.gaveUp, c.next = true, 0, false, now.Add(HealthInterval)
		return
	}
	c.next = time.Time{} // look again at the next tick
	started, _ := time.Parse(time.RFC3339Nano, d.State.StartedAt)
	if !c.answered && now.Sub(started) < t.grace {
		return // still starting
	}
	if c.failing.IsZero() {
		c.failing = now
	}
	c.fails++
	c.lastErr = fmt.Sprintf("%s: %s", t.check, err)
}

// judge picks a container that has not answered for too long to restart.
func (w *Watch) judge() {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	failing := 0
	var worst *watched
	for _, t := range w.targets {
		c := w.get(t.container)
		if c.failing.IsZero() {
			continue
		}
		failing++
		if t.alone || c.gaveUp || c.fails < frozenChecks || now.Sub(c.failing) < FrozenAfter {
			continue
		}
		if c.restarts >= MaxHealthRestarts {
			c.gaveUp = true
			continue
		}
		if worst == nil || c.failing.Before(worst.failing) {
			worst = c
		}
	}
	if worst == nil || worst.frozen || now.Sub(w.restarted) < RestartGap {
		return
	}
	if failing >= 3 && failing == len(w.targets) {
		w.Log.Warn("no app answers, so none is restarted: the server or its network is the likelier reason", "apps", failing)
		return
	}
	worst.frozen = true
	w.wake()
}

// report says what has been wrong with a container, or nil.
func (w *Watch) report(id string) *agentv1.ContainerTrouble {
	if w == nil || id == "" {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.get(id)
	unix := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.Unix()
	}
	out := &agentv1.ContainerTrouble{
		ExitedAt: unix(c.exited), ExitCode: int32(c.exitCode), OutOfMemory: c.oomExit,
		RestartedAt: unix(c.unfroze), Restarts: uint32(c.restarts), GaveUp: c.gaveUp, RetryAt: unix(c.paused),
	}
	if n := len(c.crashes); c.paused.IsZero() && w.now().Sub(c.retried) < crashOver ||
		n > 0 && c.retried.After(c.crashes[n-1].Add(-CrashWindow)) && w.now().Sub(c.crashes[n-1]) < crashOver {
		out.RetryAt = unix(c.retried) // tried again, and not over it yet
	}
	if !c.oomExit || c.oomAt.Sub(c.exited) >= oomGap {
		out.ProcessKilledAt = unix(c.oomAt)
	}
	// One check that failed may be a busy moment.
	if c.fails >= frozenChecks {
		out.UnansweredSince, out.UnansweredError = unix(c.failing), c.lastErr
	}
	if out.ExitedAt == 0 && out.ProcessKilledAt == 0 && out.UnansweredSince == 0 && out.RestartedAt == 0 && out.RetryAt == 0 {
		return nil
	}
	return out
}

// exit returns why a container last exited by itself.
func (w *Watch) exit(id string) (code int, outOfMemory, known bool) {
	if w == nil {
		return 0, false, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.get(id)
	return c.exitCode, c.oomExit, !c.exited.IsZero()
}

// explain adds what the watch heard to a new container's crash: Docker
// restarts it within moments, and forgets why it exited.
func (w *Watch) explain(crash error, d docker.ContainerDetails, memory int64) error {
	code, oom, known := w.exit(d.ID)
	switch {
	case oom || d.State.OOMKilled:
		if memory > 0 {
			return fmt.Errorf("the container ran out of memory: its limit is %s", sizeText(memory))
		}
		return errors.New("the container ran out of memory: the server had none left for it")
	case known && d.State.ExitCode == 0 && code != 0:
		return fmt.Errorf("the container exited with code %d", code)
	}
	return crash
}

// sizeText writes a memory limit the way people set it.
func sizeText(n int64) string {
	if n >= 1<<30 {
		return strconv.FormatFloat(float64(n*10/(1<<30))/10, 'f', -1, 64) + " GiB"
	}
	return strconv.FormatInt(n>>20, 10) + " MiB"
}
