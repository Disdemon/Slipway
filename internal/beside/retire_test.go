package beside

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
)

// retiring is a Docker that can forget things too.
type retiring struct {
	*fakeDocker
	nets    []docker.Network
	servers int
	stuck   string // a container that does not stop
	// patience is how long the last one had to stop.
	patience time.Duration
	forgets  bool // the swarm leaves a stopped container of each service
}

func (r *retiring) ListNetworks(context.Context, map[string]string) ([]docker.Network, error) {
	return r.nets, nil
}
func (r *retiring) StopContainer(ctx context.Context, id string, d time.Duration) error {
	if id == r.stuck {
		return errors.New("it does not stop")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.call("stop " + id)
	r.patience = d
	for i := range r.list {
		if r.list[i].ID == id {
			r.list[i].State = "exited"
		}
	}
	return nil
}
func (r *retiring) SetRestartPolicy(_ context.Context, id string, p docker.RestartPolicy) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.call("restart " + id + " " + p.Name)
	return nil
}
func (r *retiring) note(s string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.call(s)
	return nil
}
func (r *retiring) RemoveSwarmService(ctx context.Context, id string) error {
	_ = r.ScaleSwarmService(ctx, id, 0)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.forgets {
		r.list = append(r.list, docker.Container{ID: id + ".0", Names: []string{"/" + id + ".0"}, State: "exited", Labels: map[string]string{swarmService: id}})
	}
	r.services = slices.DeleteFunc(slices.Clone(r.services), func(s docker.SwarmService) bool { return s.ID == id })
	return nil
}
func (r *retiring) SwarmServers(context.Context) (int, error) { return r.servers, nil }
func (r *retiring) LeaveSwarm(context.Context) error          { return r.note("leave swarm") }
func (r *retiring) RemoveContainer(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = slices.DeleteFunc(slices.Clone(r.list), func(c docker.Container) bool { return c.ID == id })
	return nil
}
func (r *retiring) RemoveNetwork(_ context.Context, n string) error {
	return r.note("remove network " + n)
}
func (r *retiring) RemoveVolume(_ context.Context, n string) error {
	return r.note("remove volume " + n)
}
func (r *retiring) DeleteImage(_ context.Context, ref string) ([]string, error) {
	return nil, r.note("remove image " + ref)
}
func (r *retiring) PruneBuildCache(context.Context) error { return nil }

func (r *retiring) running() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.list {
		if c.Running() {
			out = append(out, c.Name())
		}
	}
	slices.Sort(out)
	return out
}

// theirServer is a server with a Dokploy whose proxy is stopped, an app, a
// database and a Compose app of it, one of its apps that its owner stopped, a
// container of somebody else's and one of DokForge's.
func theirServer(t *testing.T) (*Manager, *retiring) {
	t.Helper()
	r := &retiring{fakeDocker: &fakeDocker{details: map[string]docker.ContainerDetails{}}, servers: 1}
	m := newManager(t, r.fakeDocker)
	r.services = nil
	m.Docker = r
	r.nets = []docker.Network{{ID: "net1", Name: "dokploy-network"}, {ID: "net2", Name: "wiki_default", Labels: map[string]string{composeProject: "wiki"}}, {ID: "net3", Name: "theirs"}}
	for name, volume := range map[string]string{"dokploy": "dokploy", "dokploy-postgres": "dokploy-postgres", "shop-web": "", "shop-db": "shop-db-data"} {
		s := swarm(name, 0)
		s.Spec.TaskTemplate.ContainerSpec.Image = name + ":1@sha256:abc"
		s.Spec.TaskTemplate.Networks = append(s.Spec.TaskTemplate.Networks, struct {
			Target string `json:"Target"`
		}{"net1"})
		if volume != "" {
			s.Spec.TaskTemplate.ContainerSpec.Mounts = append(s.Spec.TaskTemplate.ContainerSpec.Mounts, struct {
				Type   string `json:"Type"`
				Source string `json:"Source"`
				Target string `json:"Target"`
			}{"volume", volume, "/data"})
		}
		r.services = append(r.services, s)
		if err := r.ScaleSwarmService(t.Context(), name, 1); err != nil {
			t.Fatal(err)
		}
	}
	// One that its owner scaled to none.
	paused := swarm("shop-paused", 0)
	paused.Spec.TaskTemplate.Networks = append(paused.Spec.TaskTemplate.Networks, struct {
		Target string `json:"Target"`
	}{"net1"})
	r.services = append(r.services, paused)
	compose := func(id, project, dir, state string) docker.Container {
		c := container(id, state, project+"_data", map[string]string{composeProject: project, composeService: "app", composeDir: dir})
		c.Names, c.Image = []string{"/" + id}, project+":1"
		return c
	}
	old := traefik()
	old.State = "exited"
	mine := docker.Container{ID: "mine", Names: []string{"/dokforge-shop-web"}, State: "running", Labels: map[string]string{"dokforge.managed": "true"}}
	mine.NetworkSettings.Networks = old.NetworkSettings.Networks
	r.list = append(r.list, old, mine,
		compose("wiki-app-1", "wiki", "/etc/dokploy/compose/wiki/code", "running"),
		compose("blog-app-1", "blog", "/etc/dokploy/compose/blog/code", "exited"),
		compose("theirs-app-1", "theirs", "/home/me/theirs", "running"))
	r.details["wiki-app-1"] = details(t, `{"HostConfig":{"RestartPolicy":{"Name":"unless-stopped"}}}`)
	if err := os.MkdirAll(m.path("/etc/dokploy/compose/wiki/code"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.Settled(true, nil)
	return m, r
}

func (m *Manager) finished(t *testing.T) Old {
	t.Helper()
	for range 400 {
		old, err := m.Look(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if old.Doing == "" {
			return old
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("it never ends")
	return Old{}
}

func TestTurningThePlatformOffAndOn(t *testing.T) {
	m, r := theirServer(t)
	before := r.running()
	if err := m.Delete(t.Context(), nil, false); err == nil || !strings.Contains(err.Error(), "off first") {
		t.Errorf("it is deleted while it runs: %v", err)
	}
	if err := m.TurnOff(t.Context()); err != nil {
		t.Fatal(err)
	}
	if old := m.finished(t); old.Off.IsZero() || old.Failed != "" || slices.ContainsFunc(old.Things, func(x Thing) bool { return x.Running }) {
		t.Errorf("off: %+v", old)
	}
	if got := r.running(); !slices.Equal(got, []string{"dokforge-shop-web", "theirs-app-1"}) {
		t.Errorf("still running: %v", got)
	}
	// Its proxy would reach nothing.
	if err := m.Change(t.Context(), true); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Errorf("%v", err)
	}
	// A new agent knows how to undo it.
	again, err := New("dokploy", r, m.NodeID, m.File, m.Log)
	if err != nil {
		t.Fatal(err)
	}
	again.Root = m.Root
	if err := again.TurnOn(t.Context()); err != nil {
		t.Fatal(err)
	}
	if old := again.finished(t); !old.Off.IsZero() || old.Failed != "" {
		t.Errorf("on: %+v", old)
	}
	if got := r.running(); !slices.Equal(got, before) {
		t.Errorf("running = %v, want %v", got, before)
	}
	if !slices.Contains(r.calls, "restart wiki-app-1 unless-stopped") || slices.Contains(r.calls, "start traefik") {
		t.Errorf("calls = %v", r.calls)
	}
}

// What does not stop is said, the rest stops, and the way back stays.
func TestTurningOffHalfway(t *testing.T) {
	m, r := theirServer(t)
	before := r.running()
	r.stuck = "wiki-app-1"
	if err := m.TurnOff(t.Context()); err != nil {
		t.Fatal(err)
	}
	if old := m.finished(t); !strings.Contains(old.Failed, "app of wiki") || old.Off.IsZero() {
		t.Errorf("%+v", old)
	}
	r.stuck = ""
	if err := m.TurnOff(t.Context()); err != nil {
		t.Fatal(err)
	}
	if old := m.finished(t); old.Failed != "" {
		t.Errorf("%+v", old)
	}
	if err := m.TurnOn(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.finished(t)
	if got := r.running(); !slices.Equal(got, before) {
		t.Errorf("running = %v, want %v", got, before)
	}
}

func TestDeletingThePlatform(t *testing.T) {
	m, r := theirServer(t)
	r.forgets = true
	if err := m.TurnOff(t.Context()); err != nil {
		t.Fatal(err)
	}
	m.finished(t)
	// Never a volume that is not its own.
	if err := m.Delete(t.Context(), []string{"dokforge-shop-db"}, false); err != nil {
		t.Fatal(err)
	}
	if old := m.finished(t); !strings.Contains(old.Failed, "not a volume of Dokploy") || len(old.Things) == 0 {
		t.Errorf("%+v", old)
	}
	if err := m.Delete(t.Context(), []string{"shop-db-data"}, true); err != nil {
		t.Fatal(err)
	}
	old := m.finished(t)
	if !old.Gone || old.Failed != "" {
		t.Fatalf("%+v", old)
	}
	if want := []string{"the volume blog_data", "the volume dokploy", "the volume dokploy-postgres", "the volume wiki_data"}; !slices.Equal(old.Kept, want) {
		t.Errorf("kept = %v, want %v", old.Kept, want)
	}
	var left []string
	for _, c := range r.list {
		left = append(left, c.Name())
	}
	slices.Sort(left)
	if !slices.Equal(left, []string{"dokforge-shop-web", "theirs-app-1"}) || len(r.services) != 0 {
		t.Errorf("left: %v, %d services", left, len(r.services))
	}
	for _, want := range []string{"remove image dokploy:1", "remove image dokploy:1@sha256:abc"} {
		if !slices.Contains(r.calls, want) {
			t.Errorf("no %q", want)
		}
	}
	var removed []string
	for _, c := range r.calls {
		if strings.HasPrefix(c, "remove volume") || strings.HasPrefix(c, "remove network") || c == "leave swarm" || strings.HasPrefix(c, "disconnect") {
			removed = append(removed, c)
		}
	}
	slices.Sort(removed)
	if want := []string{"disconnect mine dokploy-network", "leave swarm", "remove network dokploy-network", "remove network wiki_default", "remove volume shop-db-data"}; !slices.Equal(removed, want) {
		t.Errorf("removed = %v, want %v", removed, want)
	}
	if _, err := os.Stat(m.path("/etc/dokploy")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its folder is still there: %v", err)
	}
	// From now on the server is DokForge's alone.
	again, err := New("dokploy", r, m.NodeID, m.File, m.Log)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := again.Plan(t.Context())
	if st := again.Publish(t.Context(), plan, []string{"a.example.com"}, nil, nil); err != nil || plan.Beside || plan.Step != Stay || !st.GetGone() {
		t.Errorf("plan = %+v, %v, status = %v", plan, err, st)
	}
}

// Somebody else's swarm services, and the swarm with them, stay.
func TestDeletingKeepsAForeignSwarm(t *testing.T) {
	m, r := theirServer(t)
	r.services = append(r.services, swarm("monitoring", 1))
	if err := m.TurnOff(t.Context()); err != nil {
		t.Fatal(err)
	}
	if old := m.finished(t); !slices.Equal(old.Foreign, []string{"monitoring"}) {
		t.Errorf("foreign = %v", old.Foreign)
	}
	if err := m.Delete(t.Context(), nil, false); err != nil {
		t.Fatal(err)
	}
	old := m.finished(t)
	if !old.Gone || !strings.Contains(strings.Join(old.Kept, "; "), "swarm, as monitoring") || !slices.Contains(old.Kept, "the folder /etc/dokploy") {
		t.Errorf("%+v", old)
	}
	if slices.Contains(r.calls, "leave swarm") || slices.Contains(r.calls, "remove network dokploy-network") || len(r.services) != 1 {
		t.Errorf("calls = %v, %d services", r.calls, len(r.services))
	}
	if _, err := os.Stat(filepath.Join(m.path("/etc/dokploy"), "compose")); err != nil {
		t.Error(err)
	}
}
