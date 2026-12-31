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
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
)

type fakeDocker struct {
	mu       sync.Mutex
	list     []docker.Container
	services []docker.SwarmService
	details  map[string]docker.ContainerDetails
	calls    []string
	err      error
}

func (f *fakeDocker) call(s string) { f.calls = append(f.calls, s) }

func (f *fakeDocker) ListAllContainers(context.Context) ([]docker.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.list), f.err
}
func (f *fakeDocker) SwarmServices(context.Context) ([]docker.SwarmService, error) {
	return f.services, nil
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
func (f *fakeDocker) SetRestartPolicy(_ context.Context, id string, p docker.RestartPolicy) error {
	f.call("restart " + id + " " + p.Name)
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
	if err != nil || !plan.Beside || plan.Network != "dokploy-network" || plan.Alias != "slipway-edge-12345678" || plan.Step != Stay ||
		!slices.Equal(plan.Gateways, []string{"10.0.1.1", "172.17.0.1"}) {
		t.Fatalf("plan = %+v %v", plan, err)
	}
	mine := []string{"new.example.com", "Old.example.com", "stack.example.com", "dash.localhost"}
	st := m.Publish(ctx, plan, mine, nil)
	if !slices.Equal(st.GetHere(), []string{"dash.localhost", "new.example.com"}) ||
		!slices.Equal(st.GetThere(), []string{"old.example.com", "stack.example.com"}) || len(st.GetOthers()) != 0 || st.GetPorts() || st.GetMessage() != "" {
		t.Errorf("status = %v", st)
	}
	file := m.published(t)
	for _, want := range []string{"rule: \"Host(`new.example.com`)\"", `url: "http://slipway-edge-12345678:8089"`, `entryPoints: ["websecure"]`, "certResolver: letsencrypt"} {
		if !strings.Contains(file, want) {
			t.Errorf("no %s in\n%s", want, file)
		}
	}
	if strings.Contains(file, "old.example.com") || strings.Count(file, "certResolver") != 1 {
		t.Errorf("file:\n%s", file)
	}

	// Switched, it passes; and back.
	if st := m.Publish(ctx, plan, mine, []string{"old.example.com"}); !slices.Contains(st.GetHere(), "old.example.com") || !strings.Contains(m.published(t), "old.example.com") {
		t.Errorf("switched: %v", st)
	}
	if st := m.Publish(ctx, plan, mine[:1], nil); !slices.Equal(st.GetOthers(), []string{"old.example.com", "stack.example.com"}) || strings.Contains(m.published(t), "old.example.com") {
		t.Errorf("only theirs: %v", st)
	}

	// When it cannot tell whose a domain is, everything stays as it is.
	before := m.published(t)
	d.err = errors.New("docker is away")
	if st := m.Publish(ctx, plan, mine, nil); st.GetMessage() == "" || m.published(t) != before {
		t.Errorf("status = %v", st)
	}
	d.err = nil

	// Traefik takes no empty list.
	if m.Publish(ctx, plan, nil, nil); m.published(t) != "" {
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
			st := m.Publish(ctx, plan, []string{"a.example.com", "b.example.com"}, nil)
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
	if want := []string{"restart traefik always", "start traefik"}; !slices.Equal(d.calls, want) {
		t.Errorf("calls = %v", d.calls)
	}

	// A swarm would start it again.
	d.list[0].Labels = map[string]string{swarmService: "dokploy-traefik"}
	if err := m.Change(ctx, false); err == nil || !strings.Contains(err.Error(), "docker service scale dokploy-traefik=0") {
		t.Errorf("%v", err)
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
		"mine": details(t, `{"NetworkSettings":{"Networks":{"slipway":{"IPAddress":"172.20.0.4"}}}}`),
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
	if err := m.Leave(ctx, "mine", "slipway"); err == nil {
		t.Error("it left Slipway's own network")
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
	if _, err := m.Folders(ctx, App{Name: "never-seen"}); err == nil {
		t.Error("folders of an app nobody saw")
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
