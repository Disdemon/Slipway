package beside

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
)

// Once DokForge has the ports, the other platform can go: first off, which
// stops all it runs and deletes nothing, so that it can be turned on again, and
// then deleted. See docs/adr/0124-removing-the-other-platform.md.

const (
	// stillRuns is how long a deleted swarm service's containers may take to
	// stop, and goneWait to go.
	stillRuns = 30 * time.Second
	goneWait  = 90 * time.Second
	// atOnce is how many containers stop at the same time.
	atOnce = 8

	composeProject = "com.docker.compose.project"
	composeService = "com.docker.compose.service"
	composeDir     = "com.docker.compose.project.working_dir"
	stackName      = "com.docker.stack.namespace"
)

// RetireDocker is what turning the other platform off and deleting it needs
// from Docker besides Docker. *docker.Client implements it.
type RetireDocker interface {
	Docker
	RemoveSwarmService(ctx context.Context, id string) error
	SwarmServers(ctx context.Context) (int, error)
	LeaveSwarm(ctx context.Context) error
	RemoveContainer(ctx context.Context, id string) error
	RemoveNetwork(ctx context.Context, name string) error
	RemoveVolume(ctx context.Context, name string) error
	ListImages(ctx context.Context) ([]docker.Image, error)
	DeleteImage(ctx context.Context, ref string) ([]string, error)
	PruneBuildCache(ctx context.Context) error
}

var _ RetireDocker = (*docker.Client)(nil)

// Thing is something the other platform runs here: one of its apps, or a part
// of the platform itself.
type Thing struct {
	App
	// Title is what people call it, if its name is made up.
	Title string
	// Core is that it belongs to the platform itself.
	Core bool
	// Running is that at least one container of it does.
	Running bool
	// Volumes are Docker's names of those it has, and Folders the folders of
	// the server.
	Volumes, Folders []string

	service    *docker.SwarmService
	containers []docker.Container
	image      string
}

// Old is what there is of the other platform on the server.
type Old struct {
	Things []Thing
	// Foreign are swarm services that are not the platform's. They and the
	// swarm stay.
	Foreign []string
	// Folder is the platform's own, with its settings and the files it wrote
	// for its apps.
	Folder string
	// Off is since when it is turned off; zero while it is not.
	Off time.Time
	// Doing is off, on or delete while that is under way, and Failed what went
	// wrong the last time.
	Doing, Failed string
	// Gone is that it was deleted, and Kept what was left of it.
	Gone bool
	Kept []string
}

// stopped is how something ran before it was turned off.
type stopped struct {
	Service  string `json:"service,omitempty"`
	Replicas uint64 `json:"replicas,omitempty"`
	// Container is the name of one that no service looks after.
	Container string `json:"container,omitempty"`
	Restart   string `json:"restart,omitempty"`
	// Spec is what it was made with, if it may have to be made again.
	Spec json.RawMessage `json:"spec,omitempty"`
}

// under reports whether a path is in a folder, or the folder itself.
func under(p, folder string) bool {
	p = path.Clean(p)
	return p == folder || strings.HasPrefix(p, folder+"/")
}

// isCore reports whether a name is that of a part of the platform itself.
func (p Platform) isCore(name string) bool {
	return name == p.Core || name == p.Proxy || slices.Contains(p.Parts, name)
}

// look finds everything of the other platform's. What is not surely its own,
// it leaves out.
func (m *Manager) look(ctx context.Context) ([]Thing, []string, error) {
	containers, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return nil, nil, err
	}
	services, err := m.Docker.SwarmServices(ctx)
	if err != nil {
		return nil, nil, err
	}
	nets, err := m.Docker.ListNetworks(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	own := map[string]bool{} // the platform's networks, by ID and by name
	for _, n := range nets {
		if slices.Contains(m.Platform.Networks, n.Name) {
			own[n.ID], own[n.Name] = true, true
		}
	}
	// A Compose file or a stack of the platform's has a folder there.
	deployed := func(name string) bool {
		if name == "" || name != path.Base(path.Clean("/"+name)) {
			return false
		}
		for _, d := range m.Platform.Deployed {
			if st, err := os.Stat(m.path(path.Join(d, name))); err == nil && st.IsDir() {
				return true
			}
		}
		return false
	}
	var things []Thing
	var foreign []string
	byService := map[string]int{}
	for i, s := range services {
		t := Thing{App: App{Name: s.Spec.Name}, Core: m.Platform.isCore(s.Spec.Name), service: &services[i], image: s.Spec.TaskTemplate.ContainerSpec.Image}
		stack := s.Spec.Labels[stackName]
		joined := slices.ContainsFunc(s.Spec.TaskTemplate.Networks, func(n struct {
			Target string `json:"Target"`
		}) bool {
			return own[n.Target]
		})
		if !t.Core && !joined && !deployed(stack) {
			foreign = append(foreign, s.Spec.Name)
			continue
		}
		if part, ok := strings.CutPrefix(s.Spec.Name, stack+"_"); ok && stack != "" {
			t.App = App{Name: stack, Part: part}
			if one := (App{Name: stack}); one.started(part) {
				t.App = one
			}
		}
		for _, x := range s.Spec.TaskTemplate.ContainerSpec.Mounts {
			t.mounts(x.Type, x.Source, x.Source)
		}
		byService[s.Spec.Name] = len(things)
		things = append(things, t)
	}
	for _, c := range containers {
		if ours(c) {
			continue
		}
		if s := c.Labels[swarmService]; s != "" {
			if i, ok := byService[s]; ok {
				things[i].add(c)
			}
			continue
		}
		t := Thing{App: App{Name: c.Name()}, Core: m.Platform.isCore(c.Name()), image: c.Image}
		project := c.Labels[composeProject]
		switch {
		case t.Core:
		case m.Platform.Label != "" && c.Labels[m.Platform.Label] != "",
			project != "" && (under(c.Labels[composeDir], m.Platform.Folder) || deployed(project)):
			switch {
			case alone(c):
				t.App = App{Name: project}
			case project != "":
				t.App = App{Name: project, Part: c.Labels[composeService]}
			}
		default:
			continue
		}
		if i := slices.IndexFunc(things, func(o Thing) bool { return o.service == nil && o.App == t.App }); i >= 0 {
			things[i].add(c)
			continue
		}
		t.add(c)
		things = append(things, t)
	}
	slices.SortStableFunc(things, func(a, b Thing) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Part, b.Part))
	})
	slices.Sort(foreign)
	return things, foreign, nil
}

// title is an app's project and name at Coolify, whose own names for apps are
// made up.
func title(labels map[string]string) string {
	name := labels["coolify.resourceName"]
	if name == "" {
		return ""
	}
	if p := labels["coolify.projectName"]; p != "" {
		name = p + "/" + name
	}
	if n := labels["coolify.pullRequestId"]; n != "" && n != "0" {
		name += ", pull request " + n
	}
	return name
}

func (t *Thing) add(c docker.Container) {
	t.containers = append(t.containers, c)
	t.Running = t.Running || c.Running()
	t.Title = cmp.Or(t.Title, title(c.Labels))
	for _, x := range c.Mounts {
		t.mounts(x.Type, x.Name, x.Source)
	}
}

func (t *Thing) mounts(kind, volume, folder string) {
	switch {
	case kind == "volume" && volume != "" && !slices.Contains(t.Volumes, volume):
		t.Volumes = append(t.Volumes, volume)
	case kind == "bind" && folder != "" && !slices.Contains(t.Folders, folder) && !strings.HasSuffix(folder, "docker.sock"):
		t.Folders = append(t.Folders, folder)
	}
}

// Look says what there is of the other platform, and what is being done to it.
func (m *Manager) Look(ctx context.Context) (Old, error) {
	m.mu.Lock()
	out := Old{Folder: m.Platform.Folder, Off: m.state.OffAt, Doing: m.doing, Failed: m.state.Failed, Gone: m.state.Gone, Kept: slices.Clone(m.state.Kept)}
	m.mu.Unlock()
	if out.Gone {
		return out, nil
	}
	var err error
	out.Things, out.Foreign, err = m.look(ctx)
	return out, err
}

// Gone reports whether the other platform was deleted, so that the server is
// shared no more.
func (m *Manager) Gone() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.Gone
}

// IsOff reports whether the other platform is turned off.
func (m *Manager) IsOff() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.state.OffAt.IsZero()
}

// begin has one thing be done to the other platform at a time, in the
// background: it takes longer than anybody waits for an answer.
func (m *Manager) begin(ctx context.Context, doing string, check func() error, do func(context.Context) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.doing != "":
		return errors.New("something is being done to " + m.Title() + " already")
	case m.step != Stay:
		return errors.New("the ports are changing hands right now")
	case m.moving():
		return errors.New("an app is moving over right now")
	case m.state.Gone:
		return errors.New(m.Title() + " is gone already")
	case !m.state.Ports:
		return fmt.Errorf("%s's proxy still lets the visitors in. Let DokForge take over the ports first", m.Title())
	}
	if err := check(); err != nil {
		return err
	}
	m.doing, m.state.Failed = doing, ""
	ctx = context.WithoutCancel(ctx)
	go func() {
		err := do(ctx)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.doing = ""
		if err != nil {
			m.state.Failed = err.Error()
			m.Log.Warn("the other platform", "platform", m.Platform.ID, "doing", doing, "err", err)
		} else {
			m.Log.Info("the other platform", "platform", m.Platform.ID, "done", doing)
		}
		if err := m.save(); err != nil {
			m.Log.Error("what was done to the other platform is not remembered", "err", err)
		}
		if m.Wake != nil {
			go m.Wake()
		}
	}()
	return nil
}

func (m *Manager) retire() (RetireDocker, error) {
	d, ok := m.Docker.(RetireDocker)
	if !ok {
		return nil, errors.New("this agent cannot do that")
	}
	return d, nil
}

// TurnOff stops everything the other platform runs, itself first, so that it
// starts nothing again. It deletes nothing.
func (m *Manager) TurnOff(ctx context.Context) error {
	d, err := m.retire()
	if err != nil {
		return err
	}
	return m.begin(ctx, "off", func() error { return nil }, func(ctx context.Context) error { return m.turnOff(ctx, d) })
}

func (m *Manager) turnOff(ctx context.Context, d RetireDocker) error {
	things, _, err := m.look(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	// Once more after it failed: what was stopped then is known already.
	known := slices.Clone(m.state.Stopped)
	m.mu.Unlock()
	remember := func(s stopped) {
		if !slices.ContainsFunc(known, func(k stopped) bool { return k.Service == s.Service && k.Container == s.Container }) {
			known = append(known, s)
		}
	}
	for _, t := range things {
		if t.Name == m.Platform.Proxy {
			continue // it was stopped for the ports
		}
		if t.service != nil {
			n := uint64(1)
			if r := t.service.Spec.Mode.Replicated; r != nil {
				n = r.Replicas
			}
			if n > 0 {
				remember(stopped{Service: t.service.Spec.Name, Replicas: n})
			}
			continue
		}
		for _, c := range t.containers {
			if !c.Running() {
				continue // its owner stopped it
			}
			info, err := d.InspectContainer(ctx, c.ID)
			if err != nil {
				return err
			}
			remember(stopped{Container: c.Name(), Restart: info.HostConfig.RestartPolicy.Name})
		}
	}
	// Before anything stops, so that it can always be undone.
	m.mu.Lock()
	m.state.Stopped = known
	if m.state.OffAt.IsZero() {
		m.state.OffAt = m.Now()
	}
	err = m.save()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	m.units(ctx, "disable", "--now")
	errs := m.each(things, true, func(t Thing) error {
		if t.service != nil {
			return d.ScaleSwarmService(ctx, t.service.ID, 0)
		}
		var errs []error
		for _, c := range t.containers {
			if c.Name() == m.Platform.Proxy || !c.Running() {
				continue
			}
			errs = append(errs, d.SetRestartPolicy(ctx, c.ID, docker.RestartPolicy{Name: "no"}), d.StopContainer(ctx, c.ID, stopTimeout))
		}
		return errors.Join(errs...)
	})
	if errs != nil {
		return fmt.Errorf("not everything stopped: %w", errs)
	}
	return nil
}

// each does something to all of them, the platform itself first or last.
func (m *Manager) each(things []Thing, coreFirst bool, do func(Thing) error) error {
	var errs []error
	for _, core := range []bool{coreFirst, !coreFirst} {
		var wg sync.WaitGroup
		var mu sync.Mutex
		gate := make(chan struct{}, atOnce)
		for _, t := range things {
			if t.Core != core {
				continue
			}
			wg.Add(1)
			gate <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-gate }()
				if err := do(t); err != nil {
					mu.Lock()
					errs = append(errs, fmt.Errorf("%s: %w", t.App, err))
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	}
	return errors.Join(errs...)
}

// TurnOn has everything run again that ran before TurnOff.
func (m *Manager) TurnOn(ctx context.Context) error {
	d, err := m.retire()
	if err != nil {
		return err
	}
	return m.begin(ctx, "on", func() error {
		if m.state.OffAt.IsZero() {
			return errors.New(m.Title() + " is not turned off")
		}
		return nil
	}, func(ctx context.Context) error { return m.turnOn(ctx, d) })
}

func (m *Manager) turnOn(ctx context.Context, d RetireDocker) error {
	m.mu.Lock()
	known := slices.Clone(m.state.Stopped)
	m.mu.Unlock()
	things, _, err := m.look(ctx)
	if err != nil {
		return err
	}
	err = m.each(things, false, func(t Thing) error {
		if t.service != nil {
			i := slices.IndexFunc(known, func(s stopped) bool { return s.Service == t.service.Spec.Name })
			if i < 0 {
				return nil
			}
			return d.ScaleSwarmService(ctx, t.service.ID, known[i].Replicas)
		}
		var errs []error
		for _, c := range joinedLast(t.containers) {
			i := slices.IndexFunc(known, func(s stopped) bool { return s.Container == c.Name() && s.Container != "" })
			if i < 0 {
				continue
			}
			if p := known[i].Restart; p != "" {
				errs = append(errs, d.SetRestartPolicy(ctx, c.ID, docker.RestartPolicy{Name: p}))
			}
			if !c.Running() {
				errs = append(errs, d.StartContainer(ctx, c.ID))
			}
		}
		return errors.Join(errs...)
	})
	if err != nil {
		return fmt.Errorf("not everything started: %w", err)
	}
	m.units(ctx, "enable", "--now")
	m.mu.Lock()
	m.state.OffAt, m.state.Stopped = time.Time{}, nil
	m.mu.Unlock()
	return nil
}

// joinedLast puts last what is in the network of another container, such as an
// app behind a VPN: Docker refuses to start it before the other one runs.
func joinedLast(list []docker.Container) []docker.Container {
	on, joined := []docker.Container{}, []docker.Container{}
	for _, c := range list {
		if c.Joins() {
			joined = append(joined, c)
		} else {
			on = append(on, c)
		}
	}
	return append(on, joined...)
}

// authorizedKeys are the SSH keys that root can be signed in with.
const authorizedKeys = "/root/.ssh/authorized_keys"

// signsIn reports whether the platform's SSH key still opens the server. It
// stays, as its comment alone does not prove whose it is, but is named.
func (m *Manager) signsIn() bool {
	if m.Platform.Key == "" {
		return false
	}
	keys, err := os.ReadFile(m.path(authorizedKeys))
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(keys)) {
		if f := strings.Fields(line); len(f) > 2 && !strings.HasPrefix(f[0], "#") && f[len(f)-1] == m.Platform.Key {
			return true
		}
	}
	return false
}

// Delete removes the other platform once it is off: what it runs, its networks,
// its swarm if nobody else uses it, and its images. Of the data it deletes only
// the named volumes and, if asked, the platform's folder. What is kept is in
// Old.Kept.
func (m *Manager) Delete(ctx context.Context, volumes []string, folder bool) error {
	d, err := m.retire()
	if err != nil {
		return err
	}
	return m.begin(ctx, "delete", func() error {
		if m.state.OffAt.IsZero() {
			return fmt.Errorf("turn %s off first, and see that nothing is missing", m.Title())
		}
		return nil
	}, func(ctx context.Context) error { return m.remove(ctx, d, volumes, folder) })
}

func (m *Manager) remove(ctx context.Context, d RetireDocker, volumes []string, folder bool) error {
	things, foreign, err := m.look(ctx)
	if err != nil {
		return err
	}
	var errs []error
	fail := func(what string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, err))
		}
	}
	// What it is about is remembered first: once the containers are gone,
	// nothing says whose the volumes were.
	m.mu.Lock()
	theirs := slices.Clone(m.state.Volumes)
	folders := slices.Clone(m.state.Outside)
	services := slices.Clone(m.state.Services)
	names := slices.Clone(m.state.Projects)
	for _, h := range m.state.Halted {
		names = append(names, h.App.Name) // a clean-up may have deleted it
	}
	for _, t := range things {
		names = append(names, t.Name)
		for _, c := range t.containers {
			if p := c.Labels[composeProject]; p != "" {
				names = append(names, p)
			}
		}
		theirs = append(theirs, t.Volumes...)
		if t.service != nil && !slices.Contains(services, t.service.Spec.Name) {
			services = append(services, t.service.Spec.Name)
		}
		for _, f := range t.Folders {
			if !under(f, m.Platform.Folder) {
				folders = append(folders, f)
			}
		}
	}
	slices.Sort(theirs)
	slices.Sort(folders)
	slices.Sort(names)
	theirs, folders, names = slices.Compact(theirs), slices.Compact(folders), slices.Compact(names)
	m.state.Volumes, m.state.Outside, m.state.Services, m.state.Projects = theirs, folders, services, names
	m.state.Halted = nil // nothing of it starts again
	err = m.save()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	for _, v := range volumes {
		if !slices.Contains(theirs, v) {
			return fmt.Errorf("%s is not a volume of %s", v, m.Title())
		}
	}

	m.units(ctx, "disable", "--now")
	for _, u := range m.Platform.Units {
		if err := os.Remove(m.path(path.Join("/etc/systemd/system", u))); err != nil && !errors.Is(err, os.ErrNotExist) {
			fail(u, err)
		}
	}
	m.units(ctx, "daemon-reload")

	fail("", m.each(things, true, func(t Thing) error {
		if t.service != nil {
			return d.RemoveSwarmService(ctx, t.service.ID)
		}
		var errs []error
		for _, c := range t.containers {
			errs = append(errs, d.RemoveContainer(ctx, c.ID))
		}
		return errors.Join(errs...)
	}))
	fail("", m.clearOut(ctx, d, services))

	for _, v := range volumes {
		fail("volume "+v, d.RemoveVolume(ctx, v))
	}
	fail("its networks", m.dropNetworks(ctx, d, names, len(foreign) == 0))
	if list, err := d.ListAllContainers(ctx); err == nil {
		for _, c := range list {
			if strings.HasPrefix(c.Labels[docker.LabelKeeps], keepsImage) {
				fail(c.Name(), d.RemoveContainer(ctx, c.ID))
			}
		}
	}
	m.dropImages(ctx, d, things)
	if err := d.PruneBuildCache(ctx); err != nil {
		m.Log.Warn("the cache of the other platform's builds is still there", "err", err)
	}
	var kept []string
	if n, err := d.SwarmServers(ctx); err != nil {
		fail("its swarm", err)
	} else if n == 1 && len(foreign) == 0 && m.Platform.Swarm {
		fail("its swarm", d.LeaveSwarm(ctx))
	} else if n > 0 {
		kept = append(kept, "Docker's swarm, as "+cmp.Or(strings.Join(foreign, ", "), "other servers")+" use it")
	}
	if folder && len(errs) == 0 {
		fail(m.Platform.Folder, os.RemoveAll(m.path(m.Platform.Folder)))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("not everything could be deleted. Try again: %w", err)
	}
	if !folder {
		kept = append(kept, "the folder "+m.Platform.Folder)
	}
	for _, f := range folders {
		kept = append(kept, "the folder "+f)
	}
	if m.signsIn() {
		kept = append(kept, fmt.Sprintf("the SSH key %q in %s, with which it signed in here", m.Platform.Key, authorizedKeys))
	}
	for _, v := range theirs {
		if !slices.Contains(volumes, v) {
			kept = append(kept, "the volume "+v)
		}
	}
	m.mu.Lock()
	m.state.Gone, m.state.Kept = true, kept
	m.state.Stopped, m.state.Proxy, m.state.Folders = nil, nil, nil
	m.mu.Unlock()
	return nil
}

// dockersOwn are the networks that Docker itself makes.
var dockersOwn = []string{"bridge", "host", "none", "ingress", "docker_gwbridge"}

// isTheirs reports whether a network is the platform's or one of its apps', and
// whether only its name says so. Both platforms make one for a Compose file by
// hand, called like the app, and put no label on it.
func (m *Manager) isTheirs(n docker.Network, apps []string) (theirs, byName bool) {
	if strings.HasPrefix(n.Name, "dokforge") || slices.Contains(dockersOwn, n.Name) {
		return false, false
	}
	project, stack := n.Labels[composeProject], n.Labels[stackName]
	switch {
	case slices.Contains(m.Platform.Networks, n.Name),
		project != "" && slices.Contains(apps, project), stack != "" && slices.Contains(apps, stack):
		return true, false
	case project == "" && stack == "" && slices.Contains(apps, n.Name):
		return true, true
	}
	return false, false
}

// dropNetworks deletes the networks of the platform and of these apps of it.
// The platform's own stay if others are on them, too.
func (m *Manager) dropNetworks(ctx context.Context, d RetireDocker, apps []string, own bool) error {
	nets, err := d.ListNetworks(ctx, nil)
	if err != nil {
		return err
	}
	nets = slices.DeleteFunc(slices.Clone(nets), func(n docker.Network) bool {
		theirs, _ := m.isTheirs(n, apps)
		return !theirs
	})
	list, err := d.ListAllContainers(ctx)
	if err != nil {
		return err
	}
	var errs []error
	used := map[string]bool{} // by somebody else
	for _, c := range list {
		for n := range c.NetworkSettings.Networks {
			if !ours(c) {
				used[n] = true
			} else if slices.ContainsFunc(nets, func(t docker.Network) bool { return t.Name == n }) {
				// A database that was copied may still be on one.
				errs = append(errs, d.DisconnectNetwork(ctx, n, c.ID))
			}
		}
	}
	for _, n := range nets {
		_, byName := m.isTheirs(n, apps)
		if byName && used[n.Name] || !own && slices.Contains(m.Platform.Networks, n.Name) {
			continue
		}
		err := d.RemoveNetwork(ctx, n.Name)
		if err != nil && byName {
			m.Log.Warn("a network of the other platform's is still there", "network", n.Name, "err", err)
		} else if err != nil {
			errs = append(errs, fmt.Errorf("network %s: %w", n.Name, err))
		}
	}
	return errors.Join(errs...)
}

// dropImages deletes the images of what is gone, and the platform's own, of
// which some never had a container that stays, and older ones are left from its
// updates. It keeps those that a container still has: Docker does too, but could
// take their name.
func (m *Manager) dropImages(ctx context.Context, d RetireDocker, things []Thing) {
	list, err := d.ListAllContainers(ctx)
	if err != nil {
		m.Log.Warn("the other platform's images are still there", "err", err)
		return
	}
	// A swarm adds the digest: name:tag@sha256:… is an image of its own name.
	tag := func(image string) string { name, _, _ := strings.Cut(image, "@"); return name }
	used := map[string]bool{}
	for _, c := range list {
		used[tag(c.Image)] = true
	}
	for _, t := range things {
		name := tag(t.image)
		if name == "" || used[name] {
			continue
		}
		used[name] = true
		_, err := d.DeleteImage(ctx, name)
		if t.image != name {
			_, more := d.DeleteImage(ctx, t.image)
			err = errors.Join(err, more)
		}
		if err != nil {
			m.Log.Warn("an image of the other platform is still there", "image", t.image, "err", err)
		}
	}
	images, err := d.ListImages(ctx)
	if err != nil {
		m.Log.Warn("the other platform's own images are still there", "err", err)
		return
	}
	for _, i := range images {
		for _, name := range i.RepoTags {
			repo, _ := docker.SplitTag(name)
			for _, from := range []string{"docker.io/", "ghcr.io/"} {
				repo = strings.TrimPrefix(repo, from)
			}
			if !slices.Contains(m.Platform.Images, repo) || used[name] {
				continue
			}
			if _, err := d.DeleteImage(ctx, name); err != nil {
				m.Log.Warn("an image of the other platform is still there", "image", name, "err", err)
			}
		}
	}
}

// clearOut sees to it that deleted swarm services leave no containers. Docker
// stops and removes those that run. Older ones it can forget, such as after a
// restart of the server, and they hold on to their volumes.
func (m *Manager) clearOut(ctx context.Context, d RetireDocker, services []string) error {
	for start := time.Now(); ; {
		list, err := d.ListAllContainers(ctx)
		if err != nil {
			return err
		}
		list = slices.DeleteFunc(list, func(c docker.Container) bool { return !slices.Contains(services, c.Labels[swarmService]) })
		if len(list) == 0 {
			return nil
		}
		var last error
		for _, c := range list {
			if !c.Running() || time.Since(start) > stillRuns {
				// Docker may be removing it at this moment.
				if err := d.RemoveContainer(ctx, c.ID); err != nil {
					last = err
				}
			}
		}
		if time.Since(start) > goneWait {
			return errors.Join(fmt.Errorf("the container %s is still there", list[0].Name()), last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// units does something to the platform's own systemd units, if it has any here.
func (m *Manager) units(ctx context.Context, args ...string) {
	var there []string
	for _, u := range m.Platform.Units {
		if _, err := os.Stat(m.path(path.Join("/etc/systemd/system", u))); err == nil {
			there = append(there, u)
		}
	}
	if args[0] != "daemon-reload" {
		if len(there) == 0 {
			return
		}
		args = append(slices.Clone(args), there...)
	}
	if m.Root != "" {
		return // a test
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
		m.Log.Warn("the other platform's units", "args", args, "err", err, "output", strings.TrimSpace(string(out)))
	}
}
