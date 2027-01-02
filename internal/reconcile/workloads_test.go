package reconcile

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// fakeRuntime is an in-memory Docker that records the calls made to it.
type fakeRuntime struct {
	// gone are networks that could not be made.
	gone map[string]bool
	// private gives the sign-in, as Docker gets it, that an image needs.
	private map[string]string
	// refuseLogins has the registry accept no sign-in.
	refuseLogins bool
	mu           sync.Mutex
	containers   map[string]*fakeContainer
	images       map[string]bool
	calls        []string
	nextID       int
	// failStart makes StartContainer fail for containers of these images.
	failStart map[string]bool
	failPull  bool
	// cleanups is how many starts find their network deleted just before, and
	// the images nothing runs, as by a clean-up of Dokploy's.
	cleanups int
	// failRemove makes RemoveContainer fail, as while Docker restarts.
	failRemove bool
	networks   map[string]bool
	// crash makes containers of these images exit with code 1 once started.
	crash map[string]bool
	// crashOnce makes them exit once started, then Docker restarts them and
	// they run: as an app that starts before its database is ready.
	crashOnce map[string]bool
	// volumes are made, as Docker makes them, by the first mount.
	volumes map[string]docker.Volume
}

type fakeContainer struct {
	docker.Container
	cfg      docker.ContainerConfig
	exitCode int
	restarts int
	// started and finished are the times Docker inspects, if set.
	started, finished time.Time
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{containers: map[string]*fakeContainer{}, images: map[string]bool{}, failStart: map[string]bool{}, networks: map[string]bool{}, crash: map[string]bool{}, volumes: map[string]docker.Volume{}}
}

func (f *fakeRuntime) record(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

func (f *fakeRuntime) ListContainers(_ context.Context, labels map[string]string) ([]docker.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []docker.Container
	for _, c := range f.containers {
		match := true
		for k, v := range labels {
			if c.Labels[k] != v {
				match = false
			}
		}
		if match {
			out = append(out, c.Container)
		}
	}
	slices.SortFunc(out, func(a, b docker.Container) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fakeRuntime) ImageExists(_ context.Context, ref string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[ref], nil
}

func (f *fakeRuntime) TagImage(_ context.Context, source, target string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("tag %s %s", source, target)
	f.images[target] = true
	return nil
}

func (f *fakeRuntime) RemoveImage(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("untag %s", ref)
	delete(f.images, ref)
	return nil
}

func (f *fakeRuntime) PullImage(ctx context.Context, ref string) error {
	return f.PullImageAs(ctx, ref, "")
}

func (f *fakeRuntime) PullImageAs(_ context.Context, ref, auth string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if auth != "" {
		raw, _ := base64.URLEncoding.DecodeString(auth)
		var as struct{ Username, Password, ServerAddress string }
		_ = json.Unmarshal(raw, &as)
		f.record("pull %s as %s:%s at %s", ref, as.Username, as.Password, as.ServerAddress)
	} else {
		f.record("pull %s", ref)
	}
	if f.refuseLogins && auth != "" {
		return errors.New("unauthorized: incorrect username or password")
	}
	if want, ok := f.private[ref]; ok && want != auth {
		return errors.New("Head \"https://ghcr.io/v2/\": denied")
	}
	if f.failPull {
		return errors.New("pull access denied")
	}
	f.images[ref] = true
	return nil
}

func (f *fakeRuntime) CreateContainer(_ context.Context, name string, cfg docker.ContainerConfig) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := cfg.HostConfig.NetworkMode; n != "" && !f.networks[n] {
		return "", fmt.Errorf("network %s not found", n)
	}
	f.nextID++
	id := fmt.Sprintf("c%02d", f.nextID)
	f.record("create %s %s", id, name)
	f.containers[id] = &fakeContainer{
		Container: docker.Container{ID: id, Names: []string{"/" + name}, Image: cfg.Image, State: "created", Labels: cfg.Labels},
		cfg:       cfg,
	}
	for _, m := range cfg.HostConfig.Mounts {
		if _, ok := f.volumes[m.Source]; !ok && m.Type == "volume" {
			v := docker.Volume{Name: m.Source}
			if m.VolumeOptions != nil {
				v.Labels = m.VolumeOptions.Labels
			}
			f.volumes[m.Source] = v
		}
	}
	if n := cfg.HostConfig.NetworkMode; n != "" {
		f.containers[id].NetworkSettings.Networks = map[string]json.RawMessage{n: nil}
	}
	return id, nil
}

func (f *fakeRuntime) EnsureNetwork(_ context.Context, name string, _ map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.networks[name] {
		f.record("create network %s", name)
		f.networks[name] = true
	}
	return nil
}

func (f *fakeRuntime) EnsureMeshNetwork(_ context.Context, spec docker.NetworkSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.networks[spec.Name] {
		f.record("create network %s %s %s", spec.Name, spec.Subnet, spec.Bridge)
		f.networks[spec.Name] = true
	}
	return nil
}

func (f *fakeRuntime) ConnectNetworkAt(_ context.Context, network, id, ipv4 string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone[network] {
		return fmt.Errorf("connect: %w", docker.ErrNotFound)
	}
	f.record("connect %s %s at %s", id, network, ipv4)
	c := f.containers[id]
	if c.NetworkSettings.Networks == nil {
		c.NetworkSettings.Networks = map[string]json.RawMessage{}
	}
	c.NetworkSettings.Networks[network] = json.RawMessage(`{"IPAddress":"` + ipv4 + `"}`)
	return nil
}

func (f *fakeRuntime) ConnectNetwork(_ context.Context, network, id string, aliases []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("connect %s %s as %s", id, network, strings.Join(aliases, ","))
	c := f.containers[id]
	if c.NetworkSettings.Networks == nil {
		c.NetworkSettings.Networks = map[string]json.RawMessage{}
	}
	c.NetworkSettings.Networks[network] = nil
	return nil
}

// idOf takes a container's name too, as Docker does.
func (f *fakeRuntime) idOf(id string) string {
	for _, c := range f.containers {
		if c.Name() == id {
			return c.ID
		}
	}
	return id
}

func (f *fakeRuntime) StartContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	id = f.idOf(id)
	f.record("start %s", id)
	c := f.containers[id]
	if f.failStart[c.Image] {
		return errors.New("port is already allocated")
	}
	if f.cleanups > 0 {
		f.cleanups--
		n := c.cfg.HostConfig.NetworkMode
		delete(f.networks, n)
		clear(f.images)
		return fmt.Errorf("docker: 500 Internal Server Error: failed to set up container networking: network %s not found", n)
	}
	c.State = "running"
	if f.crash[c.Image] || f.crashOnce[c.Image] {
		c.State, c.exitCode = "exited", 1
	}
	return nil
}

func (f *fakeRuntime) StopContainer(_ context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	id = f.idOf(id)
	f.record("stop %s", id)
	f.containers[id].State = "exited"
	return nil
}

func (f *fakeRuntime) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRemove {
		return errors.New("docker is not answering")
	}
	f.record("remove %s", id)
	delete(f.containers, id)
	return nil
}

func (f *fakeRuntime) ListVolumes(_ context.Context, labels map[string]string) ([]docker.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []docker.Volume
	for _, v := range f.volumes {
		match := true
		for k, want := range labels {
			if v.Labels[k] != want {
				match = false
			}
		}
		if match {
			out = append(out, v)
		}
	}
	return out, nil
}

func (f *fakeRuntime) RemoveVolume(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		for _, m := range c.cfg.HostConfig.Mounts {
			if m.Source == name {
				return fmt.Errorf("volume %s is in use by %s", name, c.ID)
			}
		}
	}
	f.record("remove volume %s", name)
	delete(f.volumes, name)
	return nil
}

func (f *fakeRuntime) InspectContainer(_ context.Context, id string) (docker.ContainerDetails, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var d docker.ContainerDetails
	c, ok := f.containers[id]
	if !ok {
		// Docker takes a name too.
		for _, other := range f.containers {
			if other.Name() == id {
				c, ok = other, true
			}
		}
	}
	if !ok {
		return d, docker.ErrNotFound
	}
	if f.crashOnce[c.Image] && c.State == "exited" && c.restarts == 0 {
		// Seen exited once; Docker brings it back.
		defer func() { c.State, c.exitCode, c.restarts = "running", 0, 1 }()
	}
	d.ID, d.Name = c.ID, "/"+c.Name()
	d.RestartCount = c.restarts
	d.State.Status = c.State
	d.State.Running = c.State == "running"
	d.State.ExitCode = c.exitCode
	if !c.started.IsZero() {
		d.State.StartedAt = c.started.Format(time.RFC3339Nano)
	}
	if !c.finished.IsZero() {
		d.State.FinishedAt = c.finished.Format(time.RFC3339Nano)
	}
	ip := "10.0.0." + strings.TrimPrefix(c.ID, "c")
	d.NetworkSettings.Networks = map[string]struct {
		IPAddress string `json:"IPAddress"`
	}{"dokforge": {IPAddress: ip}}
	if n := c.cfg.HostConfig.NetworkMode; n != "" {
		d.NetworkSettings.Networks[n] = struct {
			IPAddress string `json:"IPAddress"`
		}{ip}
	}
	for n, raw := range c.NetworkSettings.Networks {
		at := ip
		var fixed struct{ IPAddress string }
		if len(raw) > 0 && json.Unmarshal(raw, &fixed) == nil && fixed.IPAddress != "" {
			at = fixed.IPAddress
		}
		d.NetworkSettings.Networks[n] = struct {
			IPAddress string `json:"IPAddress"`
		}{at}
	}
	d.State.Pid = 4000
	return d, nil
}

func (f *fakeRuntime) DisconnectNetwork(_ context.Context, network, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("disconnect %s %s", id, network)
	if c := f.containers[id]; c != nil {
		delete(c.NetworkSettings.Networks, network)
	}
	return nil
}

func (f *fakeRuntime) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

func (f *fakeRuntime) running() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, c := range f.containers {
		if c.State == "running" {
			names = append(names, c.Labels[LabelWorkload])
		}
	}
	slices.Sort(names)
	return names
}

type harness struct {
	rt      *fakeRuntime
	w       *Workloads
	desired Desired
	status  *agentv1.ReportStatusRequest
	// probe decides health checks; nil passes them all.
	probe  func(ProbeTarget) error
	probes []ProbeTarget
}

func newHarness() *harness {
	h := &harness{rt: newFakeRuntime()}
	h.w = &Workloads{
		Runtime:  h.rt,
		NodeID:   "node-1",
		Desired:  func() Desired { return h.desired },
		OnStatus: func(st *agentv1.ReportStatusRequest) { h.status = st },
		Log:      slog.New(slog.DiscardHandler),
		Probe: func(_ context.Context, t ProbeTarget) error {
			h.probes = append(h.probes, t)
			if h.probe != nil {
				return h.probe(t)
			}
			return nil
		},
		ProbeInterval: time.Millisecond,
		MinUptime:     time.Millisecond,
	}
	return h
}

func (h *harness) set(gen uint64, specs ...workload.Spec) {
	h.desired = Desired{Known: true, Generation: gen, Workloads: specs}
}

func (h *harness) pass(t *testing.T) error {
	t.Helper()
	return h.w.Reconcile(context.Background())
}

func web(image string) workload.Spec {
	return workload.Spec{Name: "web", Image: image}
}

func assertCalls(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("calls:\n got %q\nwant %q", got, want)
	}
}

func TestNothingHappensWithoutDesiredState(t *testing.T) {
	h := newHarness()
	h.rt.containers["x"] = &fakeContainer{Container: docker.Container{ID: "x", State: "running",
		Labels: map[string]string{LabelManaged: "true", LabelNode: "node-1", LabelWorkload: "old"}}}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
	if h.status != nil {
		t.Fatal("status reported without a desired state")
	}
}

func TestCreatesPullsAndIsIdempotent(t *testing.T) {
	h := newHarness()
	h.set(1, web("nginx"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := h.rt.takeCalls()
	hash := web("nginx").Hash()
	assertCalls(t, calls, "pull nginx:latest", "create c01 dokforge-web-"+hash[:8], "start c01")

	cfg := h.rt.containers["c01"].cfg
	if cfg.Labels[LabelSpecHash] != hash || cfg.Labels[LabelNode] != "node-1" || cfg.HostConfig.RestartPolicy.Name != "unless-stopped" {
		t.Fatalf("container config: %+v", cfg)
	}
	if st := h.status.GetWorkloads()[0]; st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || st.GetContainerId() != "c01" {
		t.Fatalf("status = %v", st)
	}

	// A second pass with the same spec does nothing.
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
}

// A restart is new containers of the same version, which take over like any
// other deploy's. Another deploy of a spec that runs is none.
func TestRestart(t *testing.T) {
	h := newHarness()
	h.set(1, web("nginx"))
	h.desired.Deploys = map[string]uint64{"web": 1}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()
	h.set(2, web("nginx"))
	h.desired.Deploys = map[string]uint64{"web": 2}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())

	again := web("nginx")
	again.Restarted = 3
	h.set(3, again)
	h.desired.Deploys = map[string]uint64{"web": 3}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := h.rt.takeCalls()
	for _, want := range []string{"create c02 dokforge-web-" + again.Hash()[:8], "start c02", "remove c01"} {
		if !slices.Contains(calls, want) {
			t.Errorf("no %q in %q", want, calls)
		}
	}
	if st := h.status.GetWorkloads()[0]; st.GetSpecHash() != again.Hash() || st.GetContainerId() != "c02" {
		t.Errorf("status %v", st)
	}
}

// A workload that moves to another server stops, stays as it is, and starts
// again if the move fails.
func TestKeptStoppedForAMove(t *testing.T) {
	h := newHarness()
	h.set(1, web("nginx"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()
	before := h.w.Settled()
	h.desired.Doc = &agentv1.DesiredState{Generation: 2}
	h.desired.Stopped = map[string]string{"web": "It is being moved."}
	if h.w.Settled() != before {
		t.Fatal("settled on a document before any pass")
	}
	for range 2 {
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
	}
	if h.w.Settled() != h.desired.Doc {
		t.Fatal("the pass that stopped it is not known to be over")
	}
	assertCalls(t, h.rt.takeCalls(), "stop c01")
	if st := h.status.GetWorkloads()[0]; st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_STOPPED || st.GetMessage() != "It is being moved." {
		t.Fatalf("status = %v", st)
	}
	h.desired.Stopped = nil
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "start c01")
}

func TestChangedSpecStartsNewBeforeRemovingOld(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:1.26"], h.rt.images["nginx:1.27"] = true, true
	h.set(1, web("nginx:1.26"))
	_ = h.pass(t)
	h.rt.takeCalls()

	h.set(2, web("nginx:1.27"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	hash := web("nginx:1.27").Hash()
	assertCalls(t, h.rt.takeCalls(), "create c02 dokforge-web-"+hash[:8], "start c02", "stop c01", "remove c01")
	if h.status.GetGeneration() != 2 {
		t.Fatalf("status generation = %d", h.status.GetGeneration())
	}
}

func TestChangedSpecWithHostPortsStopsOldFirst(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:1.26"], h.rt.images["nginx:1.27"] = true, true
	spec := web("nginx:1.26")
	spec.Ports = []workload.Port{{HostPort: 8080, ContainerPort: 80}}
	h.set(1, spec)
	_ = h.pass(t)
	h.rt.takeCalls()

	spec.Image = "nginx:1.27"
	h.set(2, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := h.rt.takeCalls()
	// The old container is only stopped until the new one passes, in case
	// it has to come back.
	assertCalls(t, calls, "stop c01", "create c02 dokforge-web-"+spec.Hash()[:8], "start c02", "remove c01")

	cfg := h.rt.containers["c02"].cfg
	if b := cfg.HostConfig.PortBindings["80/tcp"]; len(b) != 1 || b[0].HostPort != "8080" {
		t.Fatalf("port bindings = %+v", cfg.HostConfig.PortBindings)
	}
}

func TestRestartsStoppedContainer(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:latest"] = true
	h.set(1, web("nginx"))
	_ = h.pass(t)
	h.rt.containers["c01"].State = "exited"
	h.rt.takeCalls()

	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "start c01")
}

func TestRemovesUndesiredButNotOtherContainers(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:latest"] = true
	// Not managed by DokForge, and managed by another node on the same host.
	h.rt.containers["user"] = &fakeContainer{Container: docker.Container{ID: "user", State: "running"}}
	h.rt.containers["other"] = &fakeContainer{Container: docker.Container{ID: "other", State: "running",
		Labels: map[string]string{LabelManaged: "true", LabelNode: "node-2", LabelWorkload: "web"}}}

	h.set(1, web("nginx"), workload.Spec{Name: "api", Image: "nginx"})
	_ = h.pass(t)
	if got := h.rt.running(); !slices.Equal(got, []string{"", "api", "web", "web"}) {
		t.Fatalf("running = %q", got)
	}

	h.set(2, web("nginx"))
	h.rt.takeCalls()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if got := h.rt.running(); !slices.Equal(got, []string{"", "web", "web"}) {
		t.Fatalf("after removing api, running = %q", got)
	}
	if _, ok := h.rt.containers["user"]; !ok {
		t.Fatal("an unmanaged container was removed")
	}
	if _, ok := h.rt.containers["other"]; !ok {
		t.Fatal("another node's container was removed")
	}
}

func TestOneFailureDoesNotStopOthers(t *testing.T) {
	h := newHarness()
	h.rt.images["good:1"], h.rt.images["bad:1"] = true, true
	h.rt.failStart["bad:1"] = true
	h.set(1, workload.Spec{Name: "bad", Image: "bad:1"}, workload.Spec{Name: "good", Image: "good:1"})

	err := h.pass(t)
	if err == nil || !strings.Contains(err.Error(), "workload bad") {
		t.Fatalf("err = %v, want the bad workload's failure", err)
	}
	if got := h.rt.running(); !slices.Equal(got, []string{"good"}) {
		t.Fatalf("running = %q", got)
	}
	if len(h.rt.containers) != 1 {
		t.Fatal("the container that failed to start was left behind")
	}
	bad := h.status.GetWorkloads()[0]
	if bad.GetName() != "bad" || bad.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_FAILED || !strings.Contains(bad.GetMessage(), "port is already allocated") {
		t.Fatalf("bad status = %v", bad)
	}
}

func TestPullFailureReported(t *testing.T) {
	h := newHarness()
	h.rt.failPull = true
	h.set(1, web("private/app:1"))
	if err := h.pass(t); err == nil {
		t.Fatal("no error for a failed pull")
	}
	st := h.status.GetWorkloads()[0]
	if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_FAILED || !strings.Contains(st.GetMessage(), "pull access denied") {
		t.Fatalf("status = %v", st)
	}
}

func TestInvalidSpecLeavesContainersAlone(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:latest"] = true
	h.set(1, web("nginx"))
	_ = h.pass(t)
	h.rt.takeCalls()

	bad := web("nginx")
	bad.Volumes = []workload.Volume{{Name: "data", Path: "relative"}}
	h.set(2, bad)
	if err := h.pass(t); err == nil {
		t.Fatal("no error for an invalid spec")
	}
	assertCalls(t, h.rt.takeCalls())
}

func TestContainerConfig(t *testing.T) {
	h := newHarness()
	spec := workload.Spec{
		Name:        "db",
		Image:       "postgres:17",
		Command:     []string{"postgres", "-c", "max_connections=50"},
		Env:         map[string]string{"B": "2", "A": "1"},
		Ports:       []workload.Port{{HostPort: 5432, ContainerPort: 5432, HostIP: "127.0.0.1"}, {HostPort: 53, ContainerPort: 53, Protocol: "udp"}},
		Volumes:     []workload.Volume{{Name: "pg", Path: "/var/lib/postgresql/data"}},
		MemoryBytes: 512 << 20,
		CPUMillis:   1500,
	}
	cfg := h.w.containerConfig(spec, "postgres:17", spec.Hash())
	if !slices.Equal(cfg.Env, []string{"A=1", "B=2"}) {
		t.Errorf("Env = %q", cfg.Env)
	}
	if b := cfg.HostConfig.PortBindings["5432/tcp"]; len(b) != 1 || b[0].HostIP != "127.0.0.1" {
		t.Errorf("tcp binding = %+v", b)
	}
	if _, ok := cfg.ExposedPorts["53/udp"]; !ok {
		t.Errorf("ExposedPorts = %v", cfg.ExposedPorts)
	}
	if m := cfg.HostConfig.Mounts; len(m) != 1 || m[0].Source != "dokforge-pg" || m[0].Type != "volume" {
		t.Errorf("Mounts = %+v", m)
	}
	if cfg.HostConfig.NanoCPUs != 1_500_000_000 || cfg.HostConfig.Memory != 512<<20 {
		t.Errorf("limits = %d CPU, %d memory", cfg.HostConfig.NanoCPUs, cfg.HostConfig.Memory)
	}
}

func TestPreviewVolumesAreThrownAway(t *testing.T) {
	h := newHarness()
	h.rt.images["postgres:17"] = true
	prod := workload.Spec{Name: "shop-db", Image: "postgres:17", Volumes: []workload.Volume{{Name: "shop-pg", Path: "/data"}}}
	preview := workload.Spec{Name: "shop-pr12-db", Image: "postgres:17", Volumes: []workload.Volume{{Name: "shop-pr12-pg", Path: "/data"}}}
	h.set(1, prod, preview)
	h.desired.Discard = map[string]bool{"shop-pr12-db": true}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if v := h.rt.volumes["dokforge-shop-pr12-pg"]; v.Labels[LabelDiscard] != "true" || v.Labels[LabelWorkload] != "shop-pr12-db" || v.Labels[LabelNode] != "node-1" {
		t.Fatalf("preview volume labels = %v", v.Labels)
	}
	if v := h.rt.volumes["dokforge-shop-pg"]; v.Labels != nil {
		t.Fatalf("production volume labels = %v", v.Labels)
	}
	h.rt.takeCalls()

	// The preview goes away, and its volume with it; production's stays.
	h.set(2, prod)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := h.rt.takeCalls()
	if !slices.Contains(calls, "remove volume dokforge-shop-pr12-pg") {
		t.Fatalf("calls = %q", calls)
	}
	if _, ok := h.rt.volumes["dokforge-shop-pg"]; !ok {
		t.Fatal("production volume removed")
	}

	// Even when production goes too, its volume is kept.
	h.set(3)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.rt.volumes["dokforge-shop-pg"]; !ok {
		t.Fatal("a volume not marked to be thrown away was removed")
	}
}

type unreachableRuntime struct{ Runtime }

func (unreachableRuntime) ListContainers(context.Context, map[string]string) ([]docker.Container, error) {
	return nil, errors.New("dial unix /var/run/docker.sock: connect: no such file or directory")
}

func TestDockerUnreachableReportedPerWorkload(t *testing.T) {
	h := newHarness()
	h.w.Runtime = unreachableRuntime{}
	h.set(4, web("nginx"))
	if err := h.pass(t); err == nil {
		t.Fatal("no error when Docker is unreachable")
	}
	if h.status.GetGeneration() != 4 || len(h.status.GetWorkloads()) != 1 {
		t.Fatalf("status = %v", h.status)
	}
	st := h.status.GetWorkloads()[0]
	if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_FAILED || !strings.Contains(st.GetMessage(), "docker.sock") {
		t.Fatalf("status = %v", st)
	}
}

func TestWorkloadsJoinTheProxyNetwork(t *testing.T) {
	h := newHarness()
	// A container from before workloads joined the network.
	h.set(1, web("nginx:1.27"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()

	h.w.Network = "dokforge"
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "create network dokforge", "connect c01 dokforge as web")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls()) // already attached: nothing to do

	// New containers join at creation, under the workload name.
	h.set(2, web("nginx:1.28"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.rt.containers {
		cfg := c.cfg
		if cfg.HostConfig.NetworkMode != "dokforge" || cfg.NetworkingConfig == nil ||
			!slices.Equal(cfg.NetworkingConfig.EndpointsConfig["dokforge"].Aliases, []string{"web"}) {
			t.Fatalf("new container networking = %+v / %+v", cfg.HostConfig.NetworkMode, cfg.NetworkingConfig)
		}
	}
}

func TestRolloutOrder(t *testing.T) {
	specs := []workload.Spec{
		{Name: "w-umami", Env: map[string]string{"DATABASE_URL": "postgresql://app:pw@umami-db.shop.internal:5432/app"}},
		{Name: "w-umami-db", Env: map[string]string{"POSTGRES_DB": "app"}},
		{Name: "w-api", Env: map[string]string{"CACHE": "redis://cache.shop.internal:6379", "DB": "notumami-db.shop.internal"}},
		{Name: "w-cache"},
		// A cycle is broken at w-x: w-y, which it reaches, goes first.
		{Name: "w-x", Env: map[string]string{"Y": "y.shop.internal"}},
		{Name: "w-y", Env: map[string]string{"X": "http://x.shop.internal/"}},
	}
	names := map[string]WorkloadNames{}
	for _, s := range specs {
		names[s.Name] = WorkloadNames{Service: strings.TrimPrefix(s.Name, "w-"), Domain: "shop.internal"}
	}
	var got []string
	for _, s := range rolloutOrder(specs, names) {
		got = append(got, s.Name)
	}
	want := []string{"w-cache", "w-api", "w-umami-db", "w-umami", "w-y", "w-x"}
	if !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func TestJobConfig(t *testing.T) {
	h := newHarness()
	spec := workload.Spec{Name: "shop-web", Image: "nginx:1", Command: []string{"nginx"}, Env: map[string]string{"A": "1"},
		Ports:   []workload.Port{{HostPort: 8080, ContainerPort: 80}},
		Volumes: []workload.Volume{{Name: "shop-data", Path: "/data"}}, MemoryBytes: 256 << 20}
	h.set(1, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	cfg, err := h.w.JobConfig(context.Background(), h.desired, "shop-web", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Image != "nginx:1" || !slices.Equal(cfg.Env, []string{"A=1"}) || cfg.HostConfig.Memory != 256<<20 ||
		len(cfg.HostConfig.Mounts) != 1 || cfg.HostConfig.Mounts[0].Target != "/data" {
		t.Errorf("copied: %+v", cfg)
	}
	// No ports to clash with the service's, no restarts, and nothing that
	// makes the reconcile pass think it is the service's container.
	if cfg.ExposedPorts != nil || cfg.HostConfig.PortBindings != nil || cfg.HostConfig.RestartPolicy.Name != "no" ||
		cfg.Labels[LabelManaged] != "" || cfg.Labels[LabelWorkload] != "" || cfg.Labels[LabelNode] != "node-1" {
		t.Errorf("job config: %+v", cfg)
	}
	if _, err := h.w.JobConfig(context.Background(), h.desired, "shop-gone", false); err == nil {
		t.Error("a workload that is not desired")
	}
}

// TestJobConfigServing: a run whose new version may not be run gets the image
// of the container that serves, by its ID.
func TestJobConfigServing(t *testing.T) {
	h := newHarness()
	ctx := context.Background()
	h.rt.images["nginx:1.26"], h.rt.images["nginx:1.27"] = true, true
	h.set(1, web("nginx:1.26"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.rt.containers {
		c.ImageID = "sha256:old"
	}
	// The new version waits for its pre-deploy command.
	next := web("nginx:1.27")
	next.PreDeploy = &workload.PreDeploy{Command: "migrate"}
	h.set(2, next)
	h.desired.PreDeployStep = map[string]agentv1.PreDeployStep{next.Name: agentv1.PreDeployStep_PRE_DEPLOY_STEP_WAIT}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if cfg, err := h.w.JobConfig(ctx, h.desired, next.Name, false); err != nil || cfg.Image != "nginx:1.27" {
		t.Fatalf("new version: %v %v", cfg.Image, err)
	}
	if cfg, err := h.w.JobConfig(ctx, h.desired, next.Name, true); err != nil || cfg.Image != "sha256:old" {
		t.Fatalf("serving: %v %v", cfg.Image, err)
	}

	fresh := newHarness()
	fresh.set(1, next)
	if _, err := fresh.w.JobConfig(ctx, fresh.desired, next.Name, true); err == nil || !strings.Contains(err.Error(), "no earlier version") {
		t.Fatalf("nothing serving: %v", err)
	}
}

func TestHeldReplicaKeepsItsOldContainer(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:1.26"], h.rt.images["nginx:1.27"] = true, true
	h.set(1, web("nginx:1.26"))
	_ = h.pass(t)
	h.rt.takeCalls()

	// Its turn in the deploy has not come.
	h.set(2, web("nginx:1.27"))
	h.desired.Hold = map[string]bool{"web": true}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
	if st := h.status.GetWorkloads()[0]; st.GetContainerId() != "c01" || !strings.Contains(st.GetMessage(), "waiting") {
		t.Fatalf("held status = %v", st)
	}

	// Its turn.
	h.desired.Hold = nil
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	hash := web("nginx:1.27").Hash()
	assertCalls(t, h.rt.takeCalls(), "create c02 dokforge-web-"+hash[:8], "start c02", "stop c01", "remove c01")
}

func TestHeldReplicaWithNothingRunningStarts(t *testing.T) {
	h := newHarness()
	h.set(1, web("nginx"))
	h.desired.Hold = map[string]bool{"web": true}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if st := h.status.GetWorkloads()[0]; st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("a new replica waited: %v", st)
	}
}

// A workload a volume backup holds stopped is left alone until resumed.
func TestPausedWorkloadLeftStopped(t *testing.T) {
	h := newHarness()
	h.w.Pauses = &Pauses{}
	h.rt.images["nginx:latest"] = true
	h.set(1, web("nginx"))
	_ = h.pass(t)
	h.rt.containers["c01"].State = "exited"
	h.rt.takeCalls()

	h.w.Pauses.Pause("web", "stopped for backup #4")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
	if st := h.status.GetWorkloads()[0]; st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_STOPPED || st.GetMessage() != "stopped for backup #4" {
		t.Fatalf("status %v", st)
	}

	h.w.Pauses.Resume("web")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "start c01")
}

// A workload that is being moved is stopped and kept as it is, and starts
// again if the move fails.
func TestMovingWorkloadKeptStopped(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:latest"] = true
	h.set(1, web("nginx"))
	_ = h.pass(t)
	h.rt.takeCalls()

	const why = "It is being moved to srv-2."
	h.set(2, web("nginx"))
	h.desired.Stopped = map[string]string{"web": why}
	// The proxy shows the page that says so before the app stops, once.
	h.desired.Routes = []*agentv1.Route{{Domain: "example.com", Workload: "web", Port: 80}}
	switched := 0
	h.w.OnSwitch = func(context.Context) error {
		if switched++; !h.rt.containers["c01"].Running() {
			t.Fatal("stopped before the proxy switched")
		}
		return errors.New("a proxy in trouble does not hold up the move")
	}
	defer func() {
		if switched != 1 {
			t.Fatalf("switched %d times", switched)
		}
	}()
	for range 2 {
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
		if c := h.rt.containers["c01"]; c == nil || c.Running() {
			t.Fatalf("container %+v", c)
		}
	}
	assertCalls(t, h.rt.takeCalls(), "stop c01")
	if st := h.status.GetWorkloads()[0]; st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_STOPPED || st.GetMessage() != why {
		t.Fatalf("status %v", st)
	}

	h.set(3, web("nginx"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "start c01")
}
