package beside

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/proxy"
)

// Stopping one app of the other platform's while it moves here, and starting it
// again if that does not work out. See docs/adr/0137-moving-an-app-over.md.

// watchEvery is how often the leases are looked at.
const watchEvery = 15 * time.Second

// haltMost is the longest that a container may take to stop, if it asks for
// that.
const haltMost = 2 * time.Minute

// haltWait is how long an app may take to stop, and to start.
var haltWait = time.Minute

// halted is an app that is stopped.
type halted struct {
	App App `json:"app"`
	// Ran is what of it ran, and how.
	Ran []stopped `json:"ran,omitempty"`
	// Images and Volumes are what it needs to run again, which must outlast
	// the clean-up of the platform.
	Images  []string `json:"images,omitempty"`
	Volumes []string `json:"volumes,omitempty"`
	// Until is when it starts again by itself: dokd, which asked for the
	// stop, has to say again and again that it goes on. Zero is that it stays
	// stopped.
	Until time.Time `json:"until,omitzero"`
	// starts is that it is being started again, which nothing takes back.
	starts bool
}

// parts are the swarm services and the other containers of an app.
func (m *Manager) parts(ctx context.Context, a App) ([]docker.SwarmService, []docker.Container, error) {
	services, err := m.Docker.SwarmServices(ctx)
	if err != nil {
		return nil, nil, err
	}
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return nil, nil, err
	}
	if a.Name == "" {
		return nil, nil, nil
	}
	services = slices.DeleteFunc(services, func(s docker.SwarmService) bool {
		return !a.is(docker.Container{Labels: map[string]string{swarmService: s.Spec.Name}})
	})
	list = slices.DeleteFunc(list, func(c docker.Container) bool { return ours(c) || !a.is(c) })
	return services, list, nil
}

// haltedAt is the place of an app among the halted ones, or -1. Called with
// m.mu held.
func (m *Manager) haltedAt(a App) int {
	return slices.IndexFunc(m.state.Halted, func(h halted) bool { return h.App.key() == a.key() })
}

// surelyOff is an error if something runs that may well be an app of which
// nothing was found. Nothing would stop it, and what it saves would be lost.
func (m *Manager) surelyOff(ctx context.Context, a App) error {
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return err
	}
	if name := a.unknown(slices.DeleteFunc(list, ours)); name != "" {
		return fmt.Errorf("DokForge does not find %s at %s. %s runs there and looks like it, but has another name. Stop it there yourself, copy its data, and switch its domains one by one", a, m.Title(), name)
	}
	return nil
}

// databaseFile is what SQLite calls its files, more or less.
var databaseFile = regexp.MustCompile(`\.(db|sqlite|sqlite3)$`)

// scratch are folders whose files nobody misses.
var scratch = regexp.MustCompile(`^/(tmp|proc|sys|dev|run|var/(cache|lib/dpkg|lib/apt|tmp|run))/|/(\.cache|\.npm|node_modules|__pycache__)/`)

// wouldGo is an error if an app that the swarm runs has files that go when it
// stops. A swarm deletes the container of what does not run, with all that is
// in it and with the volumes that have no name: there would be no way back.
func (m *Manager) wouldGo(ctx context.Context, a App, services []docker.SwarmService, c docker.Container) error {
	var at []string
	i := slices.IndexFunc(services, func(s docker.SwarmService) bool { return s.Spec.Name == c.Labels[swarmService] })
	for _, x := range c.Mounts {
		if x.Type != "volume" || i >= 0 && slices.ContainsFunc(services[i].Spec.TaskTemplate.ContainerSpec.Mounts, func(s docker.SwarmMount) bool {
			return s.Type == "volume" && s.Source == x.Name
		}) {
			continue
		}
		if files, err := os.ReadDir(m.path(x.Source)); err == nil && len(files) == 0 || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		at = append(at, x.Destination)
	}
	changed, err := m.Docker.ContainerChanges(ctx, c.ID)
	if err != nil {
		return err
	}
	for _, p := range changed {
		if databaseFile.MatchString(p) && !scratch.MatchString(p) {
			at = append(at, p)
		}
	}
	if len(at) == 0 {
		return nil
	}
	return fmt.Errorf("%s keeps %s in its container at %s, and no volume there is for it, so that would be deleted as soon as the app stops. Copy what you need of it, switch its domains one by one, and stop it there yourself", a, strings.Join(distinct(at), ", "), m.Title())
}

// Halt stops an app of the other platform's, and returns once nothing of it
// runs. It starts again after lease, unless Hold says otherwise before. It says
// whether there was anything to stop.
func (m *Manager) Halt(ctx context.Context, a App, lease time.Duration) (ran bool, err error) {
	defer m.turn(a)()
	services, list, err := m.parts(ctx, a)
	if err != nil {
		return false, err
	}
	if len(services)+len(list) == 0 {
		if err := m.surelyOff(ctx, a); err != nil {
			return false, err
		}
	}
	now := halted{App: a, Until: m.Now().Add(lease)}
	var stop []func() error
	for _, s := range services {
		n := uint64(1)
		if r := s.Spec.Mode.Replicated; r != nil {
			n = r.Replicas
		}
		if n == 0 {
			continue // its owner stopped it
		}
		now.Ran = append(now.Ran, stopped{Service: s.Spec.Name, Replicas: n})
		for _, x := range s.Spec.TaskTemplate.ContainerSpec.Mounts {
			if x.Type == "volume" {
				now.Volumes = append(now.Volumes, x.Source)
			}
		}
		stop = append(stop, func() error { return m.Docker.ScaleSwarmService(ctx, s.ID, 0) })
	}
	for _, c := range list {
		if !c.Running() {
			continue
		}
		now.Images = append(now.Images, c.ImageID)
		if c.Labels[swarmService] != "" {
			if err := m.wouldGo(ctx, a, services, c); err != nil {
				return false, err
			}
			continue
		}
		d, err := m.Docker.InspectContainer(ctx, c.ID)
		if err != nil {
			return false, err
		}
		spec, err := m.Docker.ContainerSpec(ctx, c.ID)
		if err != nil {
			return false, err
		}
		patience := stopTimeout
		if own := d.Config.StopTimeout; own != nil {
			patience = min(max(patience, time.Duration(*own)*time.Second), haltMost)
		}
		now.Ran = append(now.Ran, stopped{Container: c.Name(), Restart: d.HostConfig.RestartPolicy.Name, Spec: spec})
		for _, x := range c.Mounts {
			if x.Type == "volume" {
				now.Volumes = append(now.Volumes, x.Name)
			}
		}
		stop = append(stop, func() error {
			if err := m.Docker.SetRestartPolicy(ctx, c.ID, docker.RestartPolicy{Name: "no"}); err != nil {
				return err
			}
			return m.Docker.StopContainer(ctx, c.ID, patience)
		})
	}
	// Written down before anything stops, so that it can always be undone.
	m.mu.Lock()
	switch {
	case m.doing != "" || !m.state.OffAt.IsZero():
		err = fmt.Errorf("%s is turned off, or about to be", m.Title())
	case m.state.Gone:
		err = errors.New(m.Title() + " is gone")
	default:
		if i := m.haltedAt(a); i >= 0 {
			was := m.state.Halted[i]
			now.Ran = also(now.Ran, was.Ran)
			now.Images, now.Volumes = append(now.Images, was.Images...), append(now.Volumes, was.Volumes...)
			m.state.Halted = slices.Delete(m.state.Halted, i, i+1)
		}
		now.Images, now.Volumes = distinct(now.Images), distinct(now.Volumes)
		m.state.Halted = append(m.state.Halted, now)
		err = m.save()
	}
	m.mu.Unlock()
	if err != nil {
		return false, err
	}
	// The other platform may clean up at any moment, and would delete the
	// volumes of what does not run.
	if m.Secure != nil {
		if err := m.Secure(ctx); err != nil {
			return false, fmt.Errorf("the data of %s cannot be protected from a clean-up of %s, so it was not stopped: %w", a, m.Title(), err)
		}
	}
	var wg sync.WaitGroup
	errs := make([]error, len(stop))
	for i, do := range stop {
		wg.Go(func() { errs[i] = do() })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return false, fmt.Errorf("%s does not stop at %s: %w", a, m.Title(), err)
	}
	m.Log.Info("an app of the other platform stopped to move here", "app", a.String(), "until", now.Until)
	return len(now.Ran) > 0, m.waitFor(ctx, func(ctx context.Context) (bool, error) {
		runs, err := m.runs(ctx, a)
		return !runs, err
	}, fmt.Errorf("%s still runs at %s a minute after it was stopped", a, m.Title()))
}

// also adds to what runs now what ran before an earlier stop that failed
// halfway: it counts too. If something new runs, the platform deployed the app
// again since, and that is all there is of it.
func also(now, was []stopped) []stopped {
	same := func(n stopped) func(stopped) bool {
		return func(s stopped) bool { return n.Service == s.Service && n.Container == s.Container }
	}
	redeployed := slices.ContainsFunc(now, func(n stopped) bool { return n.Container != "" && !slices.ContainsFunc(was, same(n)) })
	for _, s := range was {
		i := slices.IndexFunc(now, same(s))
		switch {
		case i < 0 && (s.Service != "" || !redeployed):
			now = append(now, s)
		case i >= 0 && now[i].Restart == "no":
			now[i].Restart = s.Restart // as the stop before set it to that
		}
	}
	return now
}

func distinct(list []string) []string {
	slices.Sort(list)
	return slices.DeleteFunc(slices.Compact(list), func(s string) bool { return s == "" })
}

// waitFor asks again and again until it is so, or late is the error.
func (m *Manager) waitFor(ctx context.Context, so func(context.Context) (bool, error), late error) error {
	for end := time.Now().Add(haltWait); ; {
		if ok, err := so(ctx); err != nil || ok {
			return err
		}
		if time.Now().After(end) {
			return late
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// runs reports whether something of an app does.
func (m *Manager) runs(ctx context.Context, a App) (bool, error) {
	services, list, err := m.parts(ctx, a)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, docker.Container.Running) || slices.ContainsFunc(services, func(s docker.SwarmService) bool {
		return s.Spec.Mode.Replicated != nil && s.Spec.Mode.Replicated.Replicas > 0
	}), nil
}

// Hold begins the lease of a halted app anew, or ends it with lease 0: the app
// then stays stopped, whatever an earlier request still says. It is an error if
// the app runs again.
func (m *Manager) Hold(ctx context.Context, a App, lease time.Duration) error {
	defer m.turn(a)()
	runs, err := m.runs(ctx, a)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.haltedAt(a)
	switch {
	case runs:
		return fmt.Errorf("something started %s at %s again meanwhile, such as a push with Auto Deploy on", a, m.Title())
	case i < 0 || m.state.Halted[i].starts:
		return fmt.Errorf("%s was started at %s again, as DokForge said nothing for a while", a, m.Title())
	case m.state.Halted[i].Until.IsZero():
		return nil
	case lease == 0:
		m.state.Halted[i].Until = time.Time{}
	default:
		m.state.Halted[i].Until = m.Now().Add(lease)
	}
	return m.save()
}

// turn waits until nothing else stops or starts an app, and returns what ends
// its own turn. Someone who changes their mind asks for a start while the app
// still stops: started then, it would stop all the same, and stay so.
func (m *Manager) turn(a App) (end func()) {
	l, _ := m.turns.LoadOrStore(a, new(sync.Mutex))
	l.(*sync.Mutex).Lock()
	return l.(*sync.Mutex).Unlock
}

// Unhalt starts an app as it ran before Halt, and returns once it runs. One that
// was not halted stays as it is.
func (m *Manager) Unhalt(ctx context.Context, a App) error { return m.unhalt(ctx, a, false) }

// unhalt is Unhalt. With due, it leaves an app alone whose lease goes on.
func (m *Manager) unhalt(ctx context.Context, a App, due bool) error {
	defer m.turn(a)()
	m.mu.Lock()
	i := m.haltedAt(a)
	if i < 0 || due && !m.due(m.state.Halted[i]) {
		m.mu.Unlock()
		return nil
	}
	was := m.state.Halted[i]
	off := m.doing != "" || !m.state.OffAt.IsZero()
	m.state.Halted[i].starts = !off
	m.mu.Unlock()
	if off {
		return fmt.Errorf("%s is turned off. Turn it on first", m.Title())
	}
	services, list, err := m.parts(ctx, a)
	if err != nil {
		return err
	}
	var errs []error
	// Docker would make a volume again that was deleted, but empty: the app
	// would run, and seem to have lost everything.
	for _, v := range was.Volumes {
		if _, err := m.Docker.GetVolume(ctx, v); errors.Is(err, docker.ErrNotFound) {
			errs = append(errs, fmt.Errorf("its volume %s was deleted there, and its data with it", v))
		} else if err != nil {
			return err
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s does not start at %s: %w", a, m.Title(), err)
	}
	// The platform may have deployed the app again meanwhile. What ran before
	// would be a second one beside that.
	redeployed := slices.ContainsFunc(list, func(c docker.Container) bool {
		return c.Running() && c.Labels[swarmService] == "" && !slices.ContainsFunc(was.Ran, func(r stopped) bool { return r.Container == c.Name() })
	})
	for _, r := range was.Ran {
		if r.Service == "" && redeployed {
			continue
		}
		if r.Service != "" {
			at := slices.IndexFunc(services, func(s docker.SwarmService) bool { return s.Spec.Name == r.Service })
			if at < 0 {
				errs = append(errs, fmt.Errorf("%s was deleted there", r.Service))
				continue
			}
			if n := services[at].Spec.Mode.Replicated; n == nil || n.Replicas == 0 {
				errs = append(errs, m.Docker.ScaleSwarmService(ctx, services[at].ID, r.Replicas))
			}
			continue
		}
		errs = append(errs, m.startAgain(ctx, r, list))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%s does not start at %s: %w", a, m.Title(), err)
	}
	if len(was.Ran) > 0 {
		if err := m.waitFor(ctx, func(ctx context.Context) (bool, error) {
			_, list, err := m.parts(ctx, a)
			return slices.ContainsFunc(list, docker.Container.Running), err
		}, fmt.Errorf("%s was started at %s again, but does not run after a minute. Look at it there", a, m.Title())); err != nil {
			return err
		}
	}
	m.Log.Info("an app of the other platform started again", "app", a.String())
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.haltedAt(a); i >= 0 {
		m.state.Halted = slices.Delete(m.state.Halted, i, i+1)
	}
	return m.save()
}

// startAgain starts a container that no service looks after, or a new one like
// it if a clean-up deleted it.
func (m *Manager) startAgain(ctx context.Context, was stopped, list []docker.Container) error {
	id := ""
	if at := slices.IndexFunc(list, func(c docker.Container) bool { return c.Name() == was.Container }); at >= 0 {
		id = list[at].ID
		if was.Spec != nil && !list[at].Running() {
			if err := m.Docker.Reattach(ctx, id, was.Spec); err != nil {
				return err
			}
		}
	} else {
		if was.Spec == nil {
			return fmt.Errorf("%s was deleted there", was.Container)
		}
		var err error
		if id, err = m.Docker.Recreate(ctx, was.Spec); err != nil {
			return err
		}
	}
	if was.Restart != "" {
		if err := m.Docker.SetRestartPolicy(ctx, id, docker.RestartPolicy{Name: was.Restart}); err != nil {
			return err
		}
	}
	return m.Docker.StartContainer(ctx, id)
}

// Watch starts halted apps again whose lease ended: dokd, which moves them
// here, is gone, and their visitors must not wait for it.
func (m *Manager) Watch(ctx context.Context) {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		m.expire(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (m *Manager) due(h halted) bool { return !h.Until.IsZero() && m.Now().After(h.Until) }

func (m *Manager) expire(ctx context.Context) {
	m.mu.Lock()
	var due []App
	for _, h := range m.state.Halted {
		if m.due(h) {
			due = append(due, h.App)
		}
	}
	m.mu.Unlock()
	for _, a := range due {
		m.Log.Warn("nobody says any more that an app of the other platform is moving, so it starts again", "app", a.String())
		if err := m.unhalt(ctx, a, true); err != nil {
			m.Log.Error("an app of the other platform is still stopped", "app", a.String(), "err", err)
		}
	}
}

// moving reports whether an app is halted for a move that goes on. Called with
// m.mu held.
func (m *Manager) moving() bool {
	return slices.ContainsFunc(m.state.Halted, func(h halted) bool { return !h.Until.IsZero() })
}

// Halted are the images and volumes of apps that are stopped and may have to
// start again.
func (m *Manager) Halted() (images, volumes []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, h := range m.state.Halted {
		images, volumes = append(images, h.Images...), append(volumes, h.Volumes...)
	}
	return distinct(images), distinct(volumes)
}

// Seen is what a host of DokForge's answers through the proxy that has the ports.
type Seen struct {
	Host string
	// Arrives is that its requests reach DokForge.
	Arrives bool
	// Status is what its first page answers with; 0 for nothing.
	Status int
}

// Ask looks at hosts as a visitor would.
func (m *Manager) Ask(ctx context.Context, hosts []string) []Seen {
	out := make([]Seen, len(hosts))
	var wg sync.WaitGroup
	gate := make(chan struct{}, atOnce)
	for i, h := range hosts {
		out[i].Host = h
		gate <- struct{}{}
		wg.Go(func() {
			defer func() { <-gate }()
			at := strings.Replace(h, "*", "www", 1)
			if a, err := m.Probe(ctx, at, proxy.BesideCheck); err == nil {
				out[i].Arrives = a.Status == http.StatusOK && a.Body == m.token
			}
			if a, err := m.Probe(ctx, at, "/"); err == nil {
				out[i].Status = a.Status
			}
		})
	}
	wg.Wait()
	return out
}
