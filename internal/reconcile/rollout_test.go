package reconcile

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// routed sets a desired state where web has a domain on port 8080.
func (h *harness) routed(gen, deploy uint64, spec workload.Spec) {
	h.desired = Desired{
		Known: true, Generation: gen, Workloads: []workload.Spec{spec},
		Deploys: map[string]uint64{spec.Name: deploy},
		Routes:  []*agentv1.Route{{Domain: "www.example.com", Workload: spec.Name, Port: 8080}},
	}
}

func TestHealthyRolloutMovesTrafficBeforeRemovingOld(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:1.26"], h.rt.images["nginx:1.27"] = true, true
	h.routed(1, 1, web("nginx:1.26"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	first := h.w.Serving("web")
	if first != "dokforge-web-"+web("nginx:1.26").Hash()[:8] {
		t.Fatalf("serving %q", first)
	}
	if len(h.probes) == 0 || h.probes[0].Path != "/" || h.probes[0].Host != "www.example.com" || h.probes[0].Strict ||
		!strings.HasSuffix(h.probes[0].Address, ":8080") {
		t.Fatalf("probes = %+v, want GET / on the route's port", h.probes)
	}
	h.rt.takeCalls()

	var atSwitch struct {
		serving    string
		containers int
	}
	h.w.OnSwitch = func(context.Context) error {
		atSwitch.serving = h.w.Serving("web")
		atSwitch.containers = len(h.rt.running())
		return nil
	}
	h.routed(2, 2, web("nginx:1.27"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	second := "dokforge-web-" + web("nginx:1.27").Hash()[:8]
	if atSwitch.serving != second || atSwitch.containers != 2 {
		t.Fatalf("at the switch: serving %q with %d containers running; want the new one, with the old still up", atSwitch.serving, atSwitch.containers)
	}
	assertCalls(t, h.rt.takeCalls(), "create c02 "+second, "start c02", "stop c01", "remove c01")
	st := h.status.GetWorkloads()[0]
	if st.GetSpecHash() != web("nginx:1.27").Hash() || st.GetFailedSpecHash() != "" {
		t.Fatalf("status = %v", st)
	}
}

func TestFailedHealthCheckKeepsOldServing(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:1.26"], h.rt.images["nginx:1.27"] = true, true
	h.routed(1, 1, web("nginx:1.26"))
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()
	oldName := h.w.Serving("web")

	bad := web("nginx:1.27")
	bad.Health = &workload.HealthCheck{Path: "/healthz", TimeoutSeconds: 1}
	h.probe = func(t ProbeTarget) error {
		if t.Path == "/healthz" {
			return errors.New("GET /healthz answered 503 Service Unavailable")
		}
		return nil
	}
	h.routed(2, 2, bad)
	err := h.pass(t)
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err = %v", err)
	}
	assertCalls(t, h.rt.takeCalls(), "create c02 dokforge-web-"+bad.Hash()[:8], "start c02", "remove c02")
	if h.w.Serving("web") != oldName || len(h.rt.running()) != 1 {
		t.Fatalf("serving %q, running %v; want the old container", h.w.Serving("web"), h.rt.running())
	}
	st := h.status.GetWorkloads()[0]
	if st.GetSpecHash() != web("nginx:1.26").Hash() || st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING ||
		st.GetFailedSpecHash() != bad.Hash() || st.GetFailedDeploy() != 2 || !strings.Contains(st.GetFailedMessage(), "did not pass within 1s") {
		t.Fatalf("status = %v", st)
	}
	// Strict: a path given on purpose must answer 2xx or 3xx.
	if p := h.probes[len(h.probes)-1]; !p.Strict || p.Path != "/healthz" {
		t.Fatalf("probe = %+v", p)
	}

	// Not retried until the desired state changes...
	if err := h.pass(t); err != nil {
		t.Fatalf("a remembered failure is logged again on every pass: %v", err)
	}
	assertCalls(t, h.rt.takeCalls())
	if h.status.GetWorkloads()[0].GetFailedDeploy() != 2 {
		t.Fatal("failure no longer reported")
	}

	// ...but a new deploy of the same spec retries it.
	h.probe = nil
	h.routed(3, 3, bad)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "create c03 dokforge-web-"+bad.Hash()[:8], "start c03", "stop c01", "remove c01")
	if st := h.status.GetWorkloads()[0]; st.GetFailedSpecHash() != "" || st.GetSpecHash() != bad.Hash() {
		t.Fatalf("status = %v", st)
	}
}

func TestStopFirstFailureRestartsOld(t *testing.T) {
	h := newHarness()
	h.rt.images["nginx:1.26"], h.rt.images["broken:1"] = true, true
	spec := web("nginx:1.26")
	spec.Volumes = []workload.Volume{{Name: "data", Path: "/data"}}
	h.set(1, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()

	h.rt.crash["broken:1"] = true
	spec.Image = "broken:1"
	h.set(2, spec)
	err := h.pass(t)
	if err == nil || !strings.Contains(err.Error(), "exited with code 1") {
		t.Fatalf("err = %v", err)
	}
	// Two copies never share the volume: the old one stops first, and comes
	// back when the new one fails.
	assertCalls(t, h.rt.takeCalls(), "stop c01", "create c02 dokforge-web-"+spec.Hash()[:8], "start c02", "remove c02", "start c01")
	if got := h.rt.running(); len(got) != 1 || h.rt.containers["c01"].State != "running" {
		t.Fatalf("running = %v", got)
	}
}

// A service that must never run twice stops its old container first, though
// the two share neither ports nor files, and gets it back when the new one
// fails.
func TestStopFirstWhenAsked(t *testing.T) {
	h := newHarness()
	h.rt.images["bot:1"], h.rt.images["bot:2"], h.rt.images["broken:1"] = true, true, true
	spec := workload.Spec{Name: "bot", Image: "bot:1", StopFirst: true}
	h.set(1, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()

	spec.Image = "bot:2"
	h.set(2, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "stop c01", "create c02 dokforge-bot-"+spec.Hash()[:8], "start c02", "remove c01")

	h.rt.crash["broken:1"] = true
	spec.Image = "broken:1"
	h.set(3, spec)
	if err := h.pass(t); err == nil {
		t.Fatal("the broken version was deployed")
	}
	assertCalls(t, h.rt.takeCalls(), "stop c02", "create c03 dokforge-bot-"+spec.Hash()[:8], "start c03", "remove c03", "start c02")
}

func TestFirstDeployFailureLeavesNothingServing(t *testing.T) {
	h := newHarness()
	h.rt.images["broken:1"] = true
	h.rt.crash["broken:1"] = true
	// A first deploy waits out crashes until its health check's timeout.
	spec := web("broken:1")
	spec.Health = &workload.HealthCheck{TimeoutSeconds: 1}
	h.routed(1, 1, spec)
	if err := h.pass(t); err == nil {
		t.Fatal("no error")
	}
	st := h.status.GetWorkloads()[0]
	if st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_FAILED || st.GetSpecHash() != "" || st.GetFailedDeploy() != 1 {
		t.Fatalf("status = %v", st)
	}
	if h.w.Serving("web") != "" {
		t.Fatalf("serving %q", h.w.Serving("web"))
	}
}

func TestFirstDeployWaitsOutARestart(t *testing.T) {
	h := newHarness()
	h.rt.images["app:1"] = true
	h.rt.crashOnce = map[string]bool{"app:1": true}
	h.routed(1, 1, web("app:1"))
	if err := h.pass(t); err != nil {
		t.Fatalf("a first deploy that Docker restarted once failed: %v", err)
	}
	if st := h.status.GetWorkloads()[0]; st.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("status = %v", st)
	}

	// An update that crashes fails at once: the old container still serves.
	h.rt.images["app:2"] = true
	h.rt.crashOnce["app:2"] = true
	h.routed(2, 2, web("app:2"))
	if err := h.pass(t); err == nil {
		t.Fatal("an update that crashed passed")
	}
	if h.w.Serving("web") == "" {
		t.Fatal("the old container stopped serving")
	}
}

func TestPullFailureFailsTheDeploy(t *testing.T) {
	h := newHarness()
	h.rt.failPull = true
	h.routed(1, 1, web("nginx:1.99"))
	if err := h.pass(t); err == nil || !strings.Contains(err.Error(), "pull nginx:1.99") {
		t.Fatalf("err = %v", err)
	}
	if st := h.status.GetWorkloads()[0]; st.GetFailedDeploy() != 1 || !strings.Contains(st.GetFailedMessage(), "pull access denied") {
		t.Fatalf("status = %v", st)
	}
}

func TestProbeFor(t *testing.T) {
	r := route{domain: "app.example.com", port: 3000}
	withPorts := workload.Spec{Ports: []workload.Port{{HostPort: 5353, ContainerPort: 53, Protocol: "udp"}, {HostPort: 8443, ContainerPort: 443}}}
	for _, tc := range []struct {
		name string
		spec workload.Spec
		r    route
		want probeSpec
	}{
		{"domain", workload.Spec{}, r, probeSpec{port: 3000, path: "/", host: "app.example.com"}},
		{"published tcp port", withPorts, route{}, probeSpec{port: 443}},
		{"nothing", workload.Spec{}, route{}, probeSpec{none: true}},
		{"path takes the route port", workload.Spec{Health: &workload.HealthCheck{Path: "/up"}}, r,
			probeSpec{port: 3000, path: "/up", host: "app.example.com", strict: true}},
		{"port only is tcp", workload.Spec{Health: &workload.HealthCheck{Port: 9000}}, r, probeSpec{port: 9000}},
		{"path on another port has no host", workload.Spec{Health: &workload.HealthCheck{Path: "/up", Port: 9000}}, r,
			probeSpec{port: 9000, path: "/up", strict: true}},
		{"timeout only keeps defaults", workload.Spec{Health: &workload.HealthCheck{TimeoutSeconds: 5}}, r,
			probeSpec{port: 3000, path: "/", host: "app.example.com"}},
	} {
		got, err := probeFor(tc.spec, tc.r)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	if _, err := probeFor(workload.Spec{Health: &workload.HealthCheck{Path: "/up"}}, route{}); err == nil {
		t.Error("a path with no port to probe was accepted")
	}
}

func TestHTTPProbe(t *testing.T) {
	var gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		switch r.URL.Path {
		case "/ok":
		case "/moved":
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		case "/broken":
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	ctx := context.Background()

	for _, tc := range []struct {
		path   string
		strict bool
		ok     bool
	}{
		{"/ok", true, true},
		{"/moved", true, true},
		{"/missing", true, false},
		{"/missing", false, true}, // an app that answers is up
		{"/broken", false, false},
	} {
		err := HTTPProbe(ctx, ProbeTarget{Address: addr, Path: tc.path, Strict: tc.strict, Host: "app.example.com"})
		if (err == nil) != tc.ok {
			t.Errorf("GET %s strict=%v: err = %v", tc.path, tc.strict, err)
		}
	}
	if gotHost != "app.example.com" {
		t.Errorf("Host = %q", gotHost)
	}
	if err := HTTPProbe(ctx, ProbeTarget{Address: addr}); err != nil {
		t.Errorf("tcp: %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	l.Close()
	if err := HTTPProbe(ctx, ProbeTarget{Address: closed}); err == nil {
		t.Error("tcp to a closed port passed")
	}
}

// After an agent restart, a rollout of one workload must not drop the
// routes of the others from the proxy while it switches.
func TestRolloutKeepsOtherWorkloadsRouted(t *testing.T) {
	h := newHarness()
	h.rt.images["app:1"], h.rt.images["app:2"] = true, true
	a, z := workload.Spec{Name: "a", Image: "app:1"}, workload.Spec{Name: "z", Image: "app:1"}
	h.set(1, a, z)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}

	// A new agent knows nothing about what serves; it rolls out a while z
	// runs unchanged.
	fresh := newHarness()
	fresh.rt = h.rt
	fresh.w.Runtime = h.rt
	var zAtSwitch string
	fresh.w.OnSwitch = func(context.Context) error { zAtSwitch = fresh.w.Serving("z"); return nil }
	a.Image = "app:2"
	fresh.set(2, a, z)
	if err := fresh.pass(t); err != nil {
		t.Fatal(err)
	}
	if zAtSwitch != "dokforge-z-"+z.Hash()[:8] {
		t.Fatalf("z served by %q while a switched", zAtSwitch)
	}
}

func TestCrashed(t *testing.T) {
	var d docker.ContainerDetails
	d.State.Running = true
	if err := crashed(d); err != nil {
		t.Fatalf("healthy: %v", err)
	}
	d.State.Running, d.State.ExitCode = false, 3
	if err := crashed(d); err == nil || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("exited: %v", err)
	}
	d.State.Running, d.State.Restarting = true, true
	if err := crashed(d); err == nil || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("restarting: %v", err)
	}
	d.State.Restarting, d.State.ExitCode, d.RestartCount = false, 0, 2
	if err := crashed(d); err == nil || !strings.Contains(err.Error(), "restarted it (2 restart(s))") {
		t.Fatalf("restarted: %v", err)
	}
}
