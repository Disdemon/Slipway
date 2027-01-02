package beside

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/internal/docker"
)

type fakeDocker struct {
	mu       sync.Mutex
	list     []docker.Container
	services []docker.SwarmService
	details  map[string]docker.ContainerDetails
	err      error
	away     bool
	gone     []string // volumes that were deleted
	changes  []string // files that containers have outside their volumes

	// Apart from mu, which those who call it may hold.
	callMu sync.Mutex
	calls  []string
}

func (f *fakeDocker) call(s string) {
	f.callMu.Lock()
	defer f.callMu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeDocker) ListAllContainers(context.Context) ([]docker.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.list), f.err
}
func (f *fakeDocker) SwarmServices(context.Context) ([]docker.SwarmService, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.services)
	for i := range out {
		if r := out[i].Spec.Mode.Replicated; r != nil {
			own := *r
			out[i].Spec.Mode.Replicated = &own
		}
	}
	return out, nil
}
func (f *fakeDocker) ListNetworks(context.Context, map[string]string) ([]docker.Network, error) {
	return nil, nil
}
func (f *fakeDocker) InspectContainer(_ context.Context, id string) (docker.ContainerDetails, error) {
	return f.details[id], nil
}
func (f *fakeDocker) set(id, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.list {
		if f.list[i].ID == id {
			f.list[i].State = state
		}
	}
}
func (f *fakeDocker) StartContainer(_ context.Context, id string) error {
	f.call("start " + id)
	f.set(id, "running")
	return nil
}
func (f *fakeDocker) StopContainer(_ context.Context, id string, _ time.Duration) error {
	f.call("stop " + id)
	f.set(id, "exited")
	return nil
}
func (f *fakeDocker) ContainerChanges(context.Context, string) ([]string, error) {
	return f.changes, nil
}
func (f *fakeDocker) SetRestartPolicy(_ context.Context, id string, p docker.RestartPolicy) error {
	f.call("restart " + id + " " + p.Name)
	return nil
}
func (f *fakeDocker) SwarmServiceAway(context.Context, string) (bool, error) { return f.away, nil }

func (f *fakeDocker) ScaleSwarmService(_ context.Context, id string, n uint64) error {
	f.call(fmt.Sprintf("scale %s %d", id, n))
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.services {
		if s := &f.services[i]; s.ID == id {
			s.Spec.Mode.Replicated.Replicas = n
			f.list = slices.DeleteFunc(f.list, func(c docker.Container) bool { return c.Labels[swarmService] == s.Spec.Name })
			if n > 0 {
				f.list = append(f.list, docker.Container{ID: id + ".1", Names: []string{"/" + s.Spec.Name + ".1.x"}, State: "running", Labels: map[string]string{swarmService: s.Spec.Name}})
			}
		}
	}
	return nil
}
func (f *fakeDocker) ContainerSpec(_ context.Context, id string) (json.RawMessage, error) {
	return json.RawMessage(`{"name":"` + id + `"}`), nil
}
func (f *fakeDocker) Recreate(_ context.Context, spec json.RawMessage) (string, error) {
	f.call("recreate " + string(spec))
	f.mu.Lock()
	defer f.mu.Unlock()
	c := traefik()
	c.State = "created"
	f.list = append(f.list, c)
	return c.ID, nil
}
func (f *fakeDocker) GetVolume(_ context.Context, name string) (docker.Volume, error) {
	if slices.Contains(f.gone, name) {
		return docker.Volume{}, fmt.Errorf("volume %s: %w", name, docker.ErrNotFound)
	}
	return docker.Volume{Name: name}, nil
}
func (f *fakeDocker) Reattach(_ context.Context, id string, _ json.RawMessage) error {
	f.call("reattach " + id)
	return nil
}
func (f *fakeDocker) ConnectNetwork(_ context.Context, n, id string, _ []string) error {
	f.call("connect " + id + " " + n)
	return nil
}
func (f *fakeDocker) DisconnectNetwork(_ context.Context, n, id string) error {
	f.call("disconnect " + id + " " + n)
	return nil
}

func details(t *testing.T, text string) docker.ContainerDetails {
	t.Helper()
	var d docker.ContainerDetails
	if err := json.Unmarshal([]byte(text), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func traefik() docker.Container {
	c := docker.Container{ID: "traefik", Names: []string{"/dokploy-traefik"}, State: "running"}
	c.NetworkSettings.Networks = map[string]json.RawMessage{
		"bridge":          json.RawMessage(`{"Gateway":"172.17.0.1"}`),
		"dokploy-network": json.RawMessage(`{"Gateway":"10.0.1.1"}`),
	}
	return c
}

// newManager shares a server with a Dokploy that has old.example.com in a
// file, and stack.example.com in the labels of a swarm service.
func newManager(t *testing.T, d *fakeDocker) *Manager {
	t.Helper()
	root := t.TempDir()
	m, err := New("dokploy", d, "node_ABCDEFGH12345678", filepath.Join(root, "beside.json"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	m.Root = root
	m.Steady = 0
	m.Probe = func(context.Context, string, string) (Answer, error) { return Answer{Body: m.token}, nil }
	dir := m.path(m.Platform.Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "old-app.yml"), "http:\n  routers:\n    old:\n      rule: Host(`old.example.com`) && PathPrefix(`/`)\n")
	var s docker.SwarmService
	s.Spec.Labels = map[string]string{"traefik.http.routers.x.rule": "Host(`stack.example.com`)", "note": "Host(`no.example.com`)"}
	d.services = append(d.services, s)
	return m
}

func write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (m *Manager) published(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.path(m.Platform.Dir), fileName))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func TestWhichDomainsPass(t *testing.T) {
	ctx := t.Context()
	d := &fakeDocker{list: []docker.Container{traefik()}}
	m := newManager(t, d)
	plan, err := m.Plan(ctx)
	if err != nil || !plan.Beside || plan.Network != "dokploy-network" || plan.Alias != "dokforge-edge-12345678" || plan.Step != Stay ||
		!slices.Equal(plan.Gateways, []string{"10.0.1.1", "172.17.0.1"}) {
		t.Fatalf("plan = %+v %v", plan, err)
	}
	mine := []string{"new.example.com", "Old.example.com", "stack.example.com", "dash.localhost"}
	st := m.Publish(ctx, plan, mine, nil, nil)
	if !slices.Equal(st.GetHere(), []string{"dash.localhost", "new.example.com"}) ||
		!slices.Equal(st.GetThere(), []string{"old.example.com", "stack.example.com"}) || len(st.GetOthers()) != 0 || st.GetPorts() || st.GetMessage() != "" {
		t.Errorf("status = %v", st)
	}
	file := m.published(t)
	for _, want := range []string{"rule: \"Host(`new.example.com`)\"", `url: "http://dokforge-edge-12345678:8089"`, `entryPoints: ["websecure"]`, "certResolver: letsencrypt"} {
		if !strings.Contains(file, want) {
			t.Errorf("no %s in\n%s", want, file)
		}
	}
	if strings.Contains(file, "old.example.com") || strings.Count(file, "certResolver") != 1 {
		t.Errorf("file:\n%s", file)
	}

	// Switched, it passes; and back.
	if st := m.Publish(ctx, plan, mine, nil, []string{"old.example.com"}); !slices.Contains(st.GetHere(), "old.example.com") || !strings.Contains(m.published(t), "old.example.com") {
		t.Errorf("switched: %v", st)
	}
	if st := m.Publish(ctx, plan, mine[:1], nil, nil); !slices.Equal(st.GetOthers(), []string{"old.example.com", "stack.example.com"}) || strings.Contains(m.published(t), "old.example.com") {
		t.Errorf("only theirs: %v", st)
	}

	// When it cannot tell whose a domain is, everything stays as it is.
	before := m.published(t)
	d.err = errors.New("docker is away")
	if st := m.Publish(ctx, plan, mine, nil, nil); st.GetMessage() == "" || m.published(t) != before {
		t.Errorf("status = %v", st)
	}
	d.err = nil

	// Traefik takes no empty list.
	if m.Publish(ctx, plan, nil, nil, nil); m.published(t) != "" {
		t.Error("a file without domains")
	}
}

func TestSaysWhenRequestsDoNotArrive(t *testing.T) {
	ctx := t.Context()
	m := newManager(t, &fakeDocker{list: []docker.Container{traefik()}})
	now := time.Now()
	var mu sync.Mutex
	m.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	answers := map[string]Answer{"a.example.com": {Body: "Hello from the old one"}, "b.example.com": {Body: m.token, Default: true}}
	m.Probe = func(_ context.Context, d, _ string) (Answer, error) {
		mu.Lock()
		defer mu.Unlock()
		return answers[d], nil
	}
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	look := func() (message string, without []string) {
		mu.Lock()
		now = now.Add(time.Minute)
		mu.Unlock()
		for range 100 { // the check runs on the side
			st := m.Publish(ctx, plan, []string{"a.example.com", "b.example.com"}, nil, nil)
			message, without = st.GetMessage(), st.GetWithoutCertificate()
			time.Sleep(time.Millisecond)
		}
		return message, without
	}
	look()
	if msg, without := look(); !strings.Contains(msg, "a.example.com") || strings.Contains(msg, "b.example.com") || !slices.Equal(without, []string{"b.example.com"}) {
		t.Errorf("%q %v", msg, without)
	}
	mu.Lock()
	answers["b.example.com"] = Answer{}
	mu.Unlock()
	look()
	if msg, _ := look(); !strings.Contains(msg, "container dokploy-traefik") {
		t.Errorf("%q", msg)
	}
	mu.Lock()
	answers["a.example.com"], answers["b.example.com"] = Answer{Body: m.token}, Answer{Body: m.token}
	mu.Unlock()
	look()
	if msg, without := look(); msg != "" || len(without) > 0 {
		t.Errorf("%q %v", msg, without)
	}
}

func TestThePortsChangeHands(t *testing.T) {
	ctx := t.Context()
	d := &fakeDocker{list: []docker.Container{traefik()}, details: map[string]docker.ContainerDetails{
		"traefik": details(t, `{"HostConfig":{"RestartPolicy":{"Name":"always"}}}`)}}
	m := newManager(t, d)
	m.Wake = func() {
		plan, err := m.Plan(ctx)
		if err != nil {
			t.Error(err)
		}
		switch plan.Step {
		case Take:
			if plan.Beside {
				t.Error("it takes the ports, but runs without them")
			}
			err = m.StopOld(ctx)
		case Back:
			if !plan.Beside {
				t.Error("it gives the ports back, but keeps them")
			}
			err = m.StartOld(ctx)
		default:
			t.Error("woken for nothing")
		}
		m.Settled(plan.Step == Take, err)
	}
	if err := m.Change(ctx, true); err == nil {
		t.Error("the ports were given back before they were taken")
	}
	if err := m.Change(ctx, false); err != nil {
		t.Fatal(err)
	}
	if want := []string{"restart traefik no", "stop traefik"}; !slices.Equal(d.calls, want) {
		t.Errorf("calls = %v", d.calls)
	}

	// It is remembered over a restart of the agent.
	again, err := New("dokploy", d, m.NodeID, m.File, m.Log)
	if err != nil {
		t.Fatal(err)
	}
	if plan, err := again.Plan(ctx); err != nil || plan.Beside {
		t.Errorf("plan = %+v %v", plan, err)
	}
	d.calls, m = nil, again
	m.Wake = func() { m.Settled(false, m.StartOld(ctx)) }
	if err := m.Change(ctx, true); err != nil {
		t.Fatal(err)
	}
	// A clean-up may have deleted its networks while it was stopped.
	if want := []string{"restart traefik always", "reattach traefik", "start traefik"}; !slices.Equal(d.calls, want) {
		t.Errorf("calls = %v", d.calls)
	}

}

// swarm is a service of a swarm that runs so many.
func swarm(name string, n uint64) docker.SwarmService {
	var s docker.SwarmService
	s.ID, s.Spec.Name = name, name
	s.Spec.Mode.Replicated = &struct {
		Replicas uint64 `json:"Replicas"`
	}{n}
	return s
}

// Set up long ago, the proxy is a service of a swarm, which would start it
// again: the service itself goes to none, and back.
// An agent that is killed while Docker stops the other proxy finds it running.
func TestTheOtherProxyIsStillStopping(t *testing.T) {
	d := &fakeDocker{list: []docker.Container{traefik()}, details: map[string]docker.ContainerDetails{"traefik": details(t, `{}`)}}
	m := newManager(t, d)
	m.Steady = 5 * time.Second
	go func() {
		time.Sleep(100 * time.Millisecond)
		d.set("traefik", "exited")
	}()
	if err := m.StartOld(t.Context()); err != nil {
		t.Fatal(err)
	}
	if list, _ := d.ListAllContainers(t.Context()); !list[0].Running() {
		t.Error("nobody has the ports")
	}
	// One that runs on is left alone.
	m.Steady, d.calls = 400*time.Millisecond, nil
	if err := m.StartOld(t.Context()); err != nil || len(d.calls) != 0 {
		t.Errorf("%v, %v", err, d.calls)
	}
}

func TestThePortsOfASwarmService(t *testing.T) {
	ctx := t.Context()
	d := &fakeDocker{services: []docker.SwarmService{swarm("dokploy-traefik", 0)}}
	_ = d.ScaleSwarmService(ctx, "dokploy-traefik", 1)
	m := newManager(t, d)
	m.Wake = func() {
		plan, err := m.Plan(ctx)
		if err != nil {
			t.Error(err)
		}
		if plan.Step == Take {
			err = m.StopOld(ctx)
		} else {
			err = m.StartOld(ctx)
		}
		m.Settled(plan.Step == Take, err)
	}
	for _, back := range []bool{false, true} {
		if err := m.Change(ctx, back); err != nil {
			t.Fatal(err)
		}
		if running := m.proxy(d.list) != nil; running != back {
			t.Errorf("back %v: it runs: %v", back, running)
		}
	}
	d.services[0].Spec.Mode.Replicated.Replicas = 2
	if err := m.Change(ctx, false); err == nil || !strings.Contains(err.Error(), "docker service scale dokploy-traefik=0") {
		t.Errorf("%v", err)
	}
}

// While the platform is there, its proxy may be back any moment, as while it
// is updated.
func TestDoesNotTakeThePortsOfAPlatformThatIsThere(t *testing.T) {
	d := &fakeDocker{}
	m := newManager(t, d)
	d.services = append(d.services, swarm("dokploy", 1))
	now := time.Now()
	m.Now = func() time.Time { return now }
	for range 3 {
		now = now.Add(time.Hour)
		if plan, err := m.Plan(t.Context()); err != nil || plan.Step != Stay {
			t.Errorf("%+v %v", plan, err)
		}
	}
}

// An app that is stopped for a last copy, or replaced, keeps its visitors away
// from the copy until someone switches the domain.
func TestAStoppedAppKeepsItsDomain(t *testing.T) {
	ctx := t.Context()
	shop := docker.Container{ID: "shop", Names: []string{"/shop-web-1"}, State: "running", Labels: map[string]string{
		"traefik.enable": "true", "traefik.http.routers.shop.rule": "Host(`shop.example.com`)", "traefik.http.routers.shop.entrypoints": "websecure"}}
	d := &fakeDocker{list: []docker.Container{traefik(), shop}}
	m := newManager(t, d)
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	there := func(when string, switched ...string) bool {
		t.Helper()
		st := m.Publish(ctx, plan, []string{"shop.example.com"}, nil, switched)
		if st.GetMessage() != "" {
			t.Errorf("%s: %s", when, st.GetMessage())
		}
		return slices.Contains(st.GetThere(), "shop.example.com")
	}
	if !there("running") {
		t.Error("running, it has no domain")
	}
	d.set("shop", "exited")
	if !there("stopped") {
		t.Error("stopped, its domain went to DokForge")
	}
	d.list = d.list[:1]
	if !there("removed") {
		t.Error("removed, its domain went to DokForge")
	}
	if m, err = New("dokploy", d, m.NodeID, m.File, m.Log); err != nil {
		t.Fatal(err)
	}
	// A new agent, and the same folder as before.
	if !m.remember(nil)["shop.example.com"] {
		t.Error("the agent forgot it")
	}
}

func TestWhatASwitchBringsAlong(t *testing.T) {
	ctx := t.Context()
	d := &fakeDocker{list: []docker.Container{traefik(), {ID: "db", Names: []string{"/db"}, State: "running", Labels: map[string]string{
		"traefik.tcp.routers.db.rule": "HostSNI(`db.example.com`)", "traefik.udp.routers.dns.entrypoints": "dns"}}}}
	m := newManager(t, d)
	dir := m.path(m.Platform.Dir)
	write(t, filepath.Join(dir, "shop.yml"), `http:
  routers:
    shop:
      rule: Host(`+"`shop.example.com`"+`)
      entryPoints: [web]
      middlewares: [redirect-to-https]
    shop-secure:
      rule: Host(`+"`shop.example.com`"+`)
      entryPoints: [websecure]
`)
	write(t, filepath.Join(dir, "api.yml"), `http:
  routers:
    api:
      rule: Host(`+"`shop.example.com`) && (PathPrefix(`/api`) || PathPrefix(`/hooks/`))"+`
      entryPoints: [websecure]
`)
	write(t, filepath.Join(dir, "plain.yml"), `http:
  routers:
    plain:
      rule: Host(`+"`plain.example.com`"+`)
      entryPoints: [web]
`)
	if err := os.Mkdir(filepath.Join(dir, "more"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "more", "wild.toml"), `[http.routers.wild]
rule = 'HostRegexp("^.+\.wild\.example\.com$")'
entryPoints = ["websecure"]
`)
	write(t, filepath.Join(dir, "old-syntax.yml"), `http:
  routers:
    w:
      rule: HostRegexp("{sub:[a-z]+}.v2.example.com")
`)
	write(t, filepath.Join(dir, "default.yml"), `http:
  routers:
    catchall:
      rule: HostRegexp("{catchall:.*}")
`)
	plan, err := m.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mine := []string{"shop.example.com", "plain.example.com", "a.wild.example.com", "b.v2.example.com", "9.v2.example.com", "new.example.com"}
	st := m.Publish(ctx, plan, mine, map[string][]string{"shop.example.com": {"/hooks"}}, []string{"shop.example.com", "plain.example.com"})
	if want := []string{"a.wild.example.com", "b.v2.example.com"}; !slices.Equal(st.GetThere(), want) {
		t.Errorf("there = %v, want %v", st.GetThere(), want)
	}
	if want := []string{"shop.example.com/api"}; !slices.Equal(st.GetLostPaths(), want) {
		t.Errorf("lost paths = %v, want %v", st.GetLostPaths(), want)
	}
	if want := []string{"plain.example.com"}; !slices.Equal(st.GetPlainHttp(), want) {
		t.Errorf("without HTTPS = %v, want %v", st.GetPlainHttp(), want)
	}
	if more := strings.Join(st.GetAlsoLost(), "; "); !strings.Contains(more, "TCP db (db.example.com)") || !strings.Contains(more, "UDP dns") || !strings.Contains(more, "wild") || strings.Contains(more, "catchall") {
		t.Errorf("also lost = %s", more)
	}
	if !slices.Contains(st.GetNewCertificates(), "shop.example.com") {
		t.Errorf("new certificates = %v", st.GetNewCertificates())
	}
	// Without HTTPS there, nobody is sent to it.
	var file dynamic
	if err := yaml.Unmarshal([]byte(m.published(t)), &file); err != nil {
		t.Fatal(err)
	}
	for name, r := range file.HTTP.Routers {
		if slices.Contains(r.EntryPoints, "web") && (len(r.Middlewares) == 0) != strings.Contains(r.Rule, "plain.") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// Traefik reads none of the folder's files when one has a name twice.
func TestAlikeDomainsKeepTheirOwnNames(t *testing.T) {
	m := newManager(t, &fakeDocker{list: []docker.Container{traefik()}})
	plan, err := m.Plan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m.Publish(t.Context(), plan, []string{"api-shop.example.com", "api.shop.example.com"}, nil, nil)
	var file dynamic
	if err := yaml.Unmarshal([]byte(m.published(t)), &file); err != nil || len(file.HTTP.Routers) != 4 {
		t.Errorf("%v\n%s", err, m.published(t))
	}
}

func TestTheCommandOnTheServer(t *testing.T) {
	d := &fakeDocker{list: []docker.Container{traefik()}, details: map[string]docker.ContainerDetails{
		"traefik": details(t, `{"HostConfig":{"RestartPolicy":{"Name":"always"}}}`)}}
	m := newManager(t, d)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			plan, err := m.Plan(ctx)
			switch plan.Step {
			case Take:
				m.Settled(true, errors.Join(err, m.StopOld(ctx)))
			case Back:
				m.Settled(false, errors.Join(err, m.StartOld(ctx)))
			case Stay:
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	if err := Ask(ctx, m.File, AskBack); err == nil || !strings.Contains(err.Error(), "has the ports already") {
		t.Errorf("%v", err)
	}
	for _, what := range []string{AskTake, AskBack} {
		if err := Ask(ctx, m.File, what); err != nil {
			t.Fatal(err)
		}
		s, err := readState(m.File)
		if err != nil || s.Ports != (what == AskTake) || s.Changing {
			t.Errorf("%s: %+v %v", what, s, err)
		}
	}
}

func TestTakesThePortsOnceTheOtherOneIsGone(t *testing.T) {
	d := &fakeDocker{}
	m := newManager(t, d)
	now := time.Now()
	m.Now = func() time.Time { return now }
	for _, tc := range []struct {
		after time.Duration
		want  Step
	}{{0, Stay}, {time.Minute, Stay}, {goneAfter, Take}} {
		now = now.Add(tc.after)
		if plan, err := m.Plan(t.Context()); err != nil || plan.Step != tc.want {
			t.Errorf("after %v: %+v %v", tc.after, plan, err)
		}
	}
	m.Settled(true, nil)
	if plan, _ := m.Plan(t.Context()); plan.Beside {
		t.Errorf("%+v", plan)
	}
}

func TestFindsTheOldApps(t *testing.T) {
	labels := func(kv ...string) docker.Container {
		c := docker.Container{Labels: map[string]string{}}
		for i := 0; i < len(kv); i += 2 {
			c.Labels[kv[i]] = kv[i+1]
		}
		return c
	}
	named := func(n string) docker.Container { return docker.Container{Names: []string{"/" + n}} }
	const project, service = "com.docker.compose.project", "com.docker.compose.service"
	// Coolify writes a Compose file for an app, whose service is called what
	// the container is.
	coolify := func(uuid, name string) docker.Container {
		c := labels("coolify.managed", "true", "coolify.name", uuid, project, uuid, service, name)
		c.Names = []string{"/" + name}
		return c
	}
	of := func(pull string, c docker.Container) docker.Container {
		c.Labels["coolify.pullRequestId"] = pull
		return c
	}
	for _, tc := range []struct {
		app  App
		c    docker.Container
		want bool
	}{
		{App{"shop-web-x1", ""}, labels(swarmService, "shop-web-x1"), true},
		{App{"shop-web-x1", ""}, labels(swarmService, "shop-web-x12"), false},
		{App{"shop-web-x1", "db"}, labels(swarmService, "shop-web-x1_db"), true},
		{App{"shop-web-x1", ""}, labels(swarmService, "shop-web-x1_db"), false},
		{App{"wiki", "my-db"}, labels(project, "wiki", service, "my_db"), true},
		{App{"wiki", "db"}, labels(project, "other", service, "db"), false},
		{App{"abc123", ""}, named("abc123-170000000000"), true},
		{App{"abc123", ""}, named("abc123"), true},
		{App{"abc123", ""}, named("abc123-web"), false},
		{App{"abc123", ""}, named("abc1234"), false},
		{App{"abc123", ""}, named("abc123-20270104T170412"), true},
		{App{"abc123", ""}, named("abc123-pr-7"), false},
		{App{"abc123", ""}, coolify("abc123", "abc123-20270104T170412"), true},
		{App{"abc123", ""}, coolify("abc123", "shop"), true},
		{App{"abc123", ""}, coolify("other", "shop"), false},
		{App{"abc123", ""}, coolify("abc123-pr-7", "abc123-pr-7"), false},
		{App{"abc123", "web"}, coolify("abc123", "abc123-20270104T170412"), false},
		// On a swarm.
		{App{"abc123", ""}, labels(swarmService, "abc123_abc123-20270104T170412"), true},
		{App{"abc123", ""}, labels(swarmService, "abc123_abc123-pr-7"), false},
		// A preview, whose Compose project was the app's own before 4.7.
		{App{"abc123", ""}, of("7", coolify("abc123", "abc123-pr-7")), false},
		{App{"abc123", ""}, of("7", coolify("abc123", "shop-pr-7")), false},
		{App{"abc123", "web"}, of("7", labels(project, "abc123", service, "web")), false},
		{App{"abc123", ""}, of("0", coolify("abc123", "abc123-20270104T170412")), true},
	} {
		if got := tc.app.is(tc.c); got != tc.want {
			t.Errorf("%v is %v %v: %v", tc.app, tc.c.Names, tc.c.Labels, got)
		}
	}
}

func TestReachesAndRemembersTheOldApp(t *testing.T) {
	ctx := t.Context()
	var db docker.Container
	if err := json.Unmarshal([]byte(`{"Id":"db","State":"running","Labels":{"com.docker.swarm.service.name":"shop-db"},"Mounts":[
		{"Type":"volume","Name":"shop-db-data","Source":"/var/lib/docker/volumes/shop-db-data/_data","Destination":"/data"}]}`), &db); err != nil {
		t.Fatal(err)
	}
	d := &fakeDocker{list: []docker.Container{traefik(), db}, details: map[string]docker.ContainerDetails{
		"db":   details(t, `{"NetworkSettings":{"Networks":{"docker_gwbridge":{"IPAddress":"172.18.0.4"},"dokploy-network":{"IPAddress":"10.0.1.9"}}}}`),
		"mine": details(t, `{"NetworkSettings":{"Networks":{"dokforge":{"IPAddress":"172.20.0.4"}}}}`),
	}}
	m := newManager(t, d)
	app := App{Name: "shop-db"}
	at, network, err := m.Reach(ctx, app, "mine")
	if err != nil || at != "10.0.1.9" || network != "dokploy-network" || !slices.Equal(d.calls, []string{"connect mine dokploy-network"}) {
		t.Errorf("%s %s %v %v", at, network, err, d.calls)
	}
	if err := m.Leave(ctx, "mine", network); err != nil {
		t.Error(err)
	}
	if err := m.Leave(ctx, "mine", "dokforge"); err == nil {
		t.Error("it left DokForge's own network")
	}
	for _, there := range []bool{true, false} {
		if !there {
			d.list = d.list[:1] // stopped, a swarm keeps no container
		}
		f, err := m.Folders(ctx, app)
		if err != nil || f["/data"].Source != "shop-db-data" || f["/data"].Type != "volume" {
			t.Errorf("there %v: %v %v", there, f, err)
		}
	}
	if _, _, err := m.Reach(ctx, app, "mine"); err == nil || !strings.Contains(err.Error(), "Start it there") {
		t.Errorf("%v", err)
	}
	// What a service left behind when it moved to another server is not copied.
	db.State, db.Labels["com.docker.swarm.service.id"] = "exited", "s1"
	d.list, d.away = append(d.list, db), true
	if _, err := m.Folders(ctx, app); err == nil || !strings.Contains(err.Error(), "another server") {
		t.Errorf("old files of a service that runs elsewhere: %v", err)
	}
	if _, err := m.Folders(ctx, App{Name: "never-seen"}); err == nil {
		t.Error("folders of an app nobody saw")
	}
	// It was stopped before DokForge first asked, and its service says where
	// its files are.
	var s docker.SwarmService
	if err := json.Unmarshal([]byte(`{"ID":"s2","Spec":{"Name":"never-seen","TaskTemplate":{"ContainerSpec":{"Mounts":[
		{"Type":"volume","Source":"never-seen-data","Target":"/data"},{"Type":"bind","Source":"/srv/x","Target":"/x"},{"Type":"tmpfs","Target":"/tmp"}]}}}}`), &s); err != nil {
		t.Fatal(err)
	}
	d.services, d.away = append(d.services, s), false
	want := map[string]docker.Mount{"/data": {Type: "volume", Source: "never-seen-data"}, "/x": {Type: "bind", Source: "/srv/x"}}
	if f, err := m.Folders(ctx, App{Name: "never-seen"}); err != nil || !maps.Equal(f, want) {
		t.Errorf("folders of a service that is stopped: %v %v", f, err)
	}
	d.away = true
	if _, err := m.Folders(ctx, App{Name: "never-seen"}); err == nil || !strings.Contains(err.Error(), "another server") {
		t.Errorf("folders of a service that runs elsewhere: %v", err)
	}
}

func TestTheCertificatesComeAlong(t *testing.T) {
	m := newManager(t, &fakeDocker{})
	pair := func(until time.Time, names ...string) map[string]any {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]},
			DNSNames: names, NotBefore: time.Now().Add(-time.Hour), NotAfter: until}, &x509.Certificate{SerialNumber: big.NewInt(1)}, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		k, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"certificate": base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			"key": base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k}))}
	}
	if _, n, err := m.Certificates([]string{"a.example.com"}); n != 0 || err != nil {
		t.Errorf("without a file: %d %v", n, err)
	}
	raw, err := json.Marshal(map[string]any{"letsencrypt": map[string]any{"Account": map[string]any{"Email": "x"}, "Certificates": []any{
		pair(time.Now().Add(240*time.Hour), "a.example.com"), pair(time.Now().Add(-time.Minute), "late.example.com"),
		pair(time.Now().Add(240*time.Hour), "theirs.example.com"), map[string]any{"certificate": "?", "key": "?"}}}, "unused": nil})
	if err != nil {
		t.Fatal(err)
	}
	write(t, m.path(m.Platform.Certificates), string(raw))
	archive, n, err := m.Certificates([]string{"A.example.com", "late.example.com", "none.example.com"})
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	var files []string
	for tr := tar.NewReader(bytes.NewReader(archive)); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			files = append(files, strings.TrimPrefix(h.Name, letsEncrypt+"/"))
		}
	}
	slices.Sort(files)
	if !slices.Equal(files, []string{"a.example.com/a.example.com.crt", "a.example.com/a.example.com.json", "a.example.com/a.example.com.key"}) {
		t.Errorf("files = %v", files)
	}
}

// The other platform's folder can hold anything: only ordinary files of a
// size a route can have are read.
func TestReadsOnlyOrdinaryFiles(t *testing.T) {
	dir := t.TempDir()
	good, large := filepath.Join(dir, "a.yml"), filepath.Join(dir, "b.yml")
	if err := os.WriteFile(good, []byte("x: 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(large, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, 17<<20); err != nil {
		t.Fatal(err)
	}
	if b, err := readTheirs(good); err != nil || string(b) != "x: 1" {
		t.Errorf("%q %v", b, err)
	}
	for _, odd := range []string{large, dir} {
		if _, err := readTheirs(odd); !errors.Is(err, errOdd) {
			t.Errorf("%s: %v", odd, err)
		}
	}
}
