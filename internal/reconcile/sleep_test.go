package reconcile

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/uptime"
	"github.com/Disdemon/DokForge/internal/workload"
)

// sleepBox is a container whose app is a real web server on this machine.
type sleepBox struct {
	mu            sync.Mutex
	running       bool
	starts, stops int
	failStart     error
	bootTime      time.Duration
	upAt          time.Time
	app           *httptest.Server
}

func (b *sleepBox) StartContainer(context.Context, string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.starts++
	if b.failStart != nil {
		return b.failStart
	}
	b.running, b.upAt = true, time.Now().Add(b.bootTime)
	return nil
}

func (b *sleepBox) StopContainer(context.Context, string, time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stops++
	b.running = false
	return nil
}

func (b *sleepBox) InspectContainer(context.Context, string) (docker.ContainerDetails, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var d docker.ContainerDetails
	d.State.Running = b.running
	if b.running {
		d.NetworkSettings.Networks = map[string]struct {
			IPAddress string `json:"IPAddress"`
		}{"net": {IPAddress: "127.0.0.1"}}
	}
	return d, nil
}

func (b *sleepBox) up() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running && !time.Now().Before(b.upAt)
}

func (b *sleepBox) counts() (starts, stops int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.starts, b.stops
}

// clock is a time the tests move on.
type clock struct{ ns atomic.Int64 }

func newClock() *clock {
	c := &clock{}
	c.ns.Store(time.Now().UnixNano())
	return c
}
func (c *clock) now() time.Time          { return time.Unix(0, c.ns.Load()) }
func (c *clock) forward(d time.Duration) { c.ns.Add(int64(d)) }

const idleFor = 10 * time.Minute

// newSleeper has one awake app at web.test that may sleep after idleFor, in
// front of it a server for its visitors.
func newSleeper(t *testing.T, app http.HandlerFunc) (*Sleeper, *sleepBox, *clock, *httptest.Server) {
	t.Helper()
	box := &sleepBox{running: true, app: httptest.NewServer(app)}
	t.Cleanup(box.app.Close)
	c := newClock()
	s := &Sleeper{Runtime: box, Pauses: &Pauses{}, Log: slog.New(slog.DiscardHandler), Now: c.now,
		File: filepath.Join(t.TempDir(), "asleep.json"),
		Probe: func(context.Context, ProbeTarget) error {
			if !box.up() {
				return errors.New("connection refused")
			}
			return nil
		}}
	u, _ := url.Parse(box.app.URL)
	port, _ := strconv.Atoi(u.Port())
	s.settle(workload.Spec{Name: "web", Image: "app"}, "box", "net", route{domain: "web.test", port: port}, idleFor)
	s.setRoutes([]sleepRoute{{domain: "Web.test", workload: "web", port: uint32(port), container: "box", ip: "127.0.0.1"}})
	front := httptest.NewServer(s)
	t.Cleanup(front.Close)
	return s, box, c, front
}

func visit(t *testing.T, front *httptest.Server, path string, headers ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, front.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "web.test"
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return &http.Response{}, ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// visitsOver waits until every visit counts as over: a visitor has its whole
// answer a moment before that, and it must not end after the clock moved on.
func visitsOver(t *testing.T, s *Sleeper) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		open := s.apps["web"].open
		s.mu.Unlock()
		if open == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d visits still open", open)
		}
	}
}

func asleep(s *Sleeper) bool { return s.Asleep("web", "box") }

func TestSleepAndWake(t *testing.T) {
	s, box, c, front := newSleeper(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Host+" "+r.RequestURI+" "+r.Header.Get("X-Forwarded-For")+" "+r.Header.Get("X-Forwarded-Proto"))
	})
	box.bootTime = 200 * time.Millisecond

	// Visitors keep it awake.
	c.forward(idleFor - time.Second)
	if _, body := visit(t, front, "/a%2Fb?x=1;y&z", "X-Forwarded-For", "203.0.113.9", "X-Forwarded-Proto", "https"); body != "web.test /a%2Fb?x=1;y&z 203.0.113.9 https" {
		t.Fatalf("the app saw %q", body)
	}
	visitsOver(t, s)
	c.forward(2 * time.Second)
	s.Check(t.Context())
	if asleep(s) {
		t.Fatal("asleep right after a visitor")
	}

	c.forward(idleFor)
	s.Check(t.Context())
	if _, stops := box.counts(); !asleep(s) || stops != 1 {
		t.Fatalf("asleep %v after %d stops; want one", asleep(s), stops)
	}
	if st := s.status("web"); st.GetAsleepSince() != c.now().Unix() {
		t.Fatalf("status %v", st)
	}
	s.Check(t.Context())

	// DokForge's own checks are answered for it.
	resp, _ := visit(t, front, "/", "User-Agent", uptime.AgentPrefix+"v1")
	if resp.StatusCode != http.StatusOK || resp.Header.Get(uptime.AsleepHeader) == "" || !asleep(s) {
		t.Fatalf("a check got %s, asleep %v", resp.Status, asleep(s))
	}

	// Everyone who comes at once waits for the one start.
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			if resp, body := visit(t, front, "/hi"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "web.test /hi") {
				t.Errorf("a visitor got %d %q", resp.StatusCode, body)
			}
		})
	}
	wg.Wait()
	if starts, stops := box.counts(); starts != 1 || stops != 1 || asleep(s) {
		t.Fatalf("%d starts, %d stops, asleep %v; want one each, awake", starts, stops, asleep(s))
	}
	if st := s.status("web"); st.GetAsleepSince() != 0 || st.GetWokenAt() == 0 {
		t.Fatalf("status %v", st)
	}

	// Checks do not keep it awake either.
	visitsOver(t, s)
	c.forward(idleFor + time.Second)
	visit(t, front, "/", "User-Agent", uptime.AgentPrefix+"v1")
	s.Check(t.Context())
	if !asleep(s) {
		t.Fatal("an uptime check kept it awake")
	}
}

// A request that goes on, such as an event stream, counts as a visitor for
// as long as it does, and gets each part as it is written.
func TestSleepWaitsForOpenRequests(t *testing.T) {
	more := make(chan struct{})
	s, _, c, front := newSleeper(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "one")
		w.(http.Flusher).Flush()
		<-more
		_, _ = io.WriteString(w, "two")
	})
	req, _ := http.NewRequest(http.MethodGet, front.URL, nil)
	req.Host = "web.test"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	part := make([]byte, 3)
	if _, err := io.ReadFull(resp.Body, part); err != nil || string(part) != "one" {
		t.Fatalf("first part %q, %v", part, err)
	}
	c.forward(5 * idleFor)
	s.Check(t.Context())
	if asleep(s) {
		t.Fatal("asleep during a request")
	}
	close(more)
	if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != "two" {
		t.Fatalf("the rest %q, %v", rest, err)
	}
	// The time starts over when it ends.
	time.Sleep(50 * time.Millisecond)
	s.Check(t.Context())
	if asleep(s) {
		t.Fatal("asleep right after a long request")
	}
	c.forward(idleFor)
	if s.Check(t.Context()); !asleep(s) {
		t.Fatal("still awake")
	}
}

// WebSockets pass through.
func TestSleepWebSocket(t *testing.T) {
	s, _, c, front := newSleeper(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			t.Errorf("no upgrade in %v", r.Header)
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_, _ = io.Copy(conn, buf)
	})
	conn, err := net.Dial("tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: web.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var got strings.Builder
	buf := make([]byte, 512)
	for !strings.Contains(got.String(), "\r\n\r\n") {
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatal(got.String(), err)
		}
		got.Write(buf[:n])
	}
	_, _ = io.WriteString(conn, "ping")
	n, err := conn.Read(buf)
	if err != nil || string(buf[:n]) != "ping" {
		t.Fatalf("echo %q, %v", buf[:n], err)
	}
	c.forward(5 * idleFor)
	if s.Check(t.Context()); asleep(s) {
		t.Fatal("asleep with a WebSocket open")
	}
	conn.Close()
}

func TestSleepWakeFails(t *testing.T) {
	s, box, c, front := newSleeper(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	c.forward(idleFor)
	s.Check(t.Context())
	box.failStart = errors.New("no such container")
	if resp, body := visit(t, front, "/", "Accept", "text/html"); resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "did not start") {
		t.Fatalf("got %s %q", resp.Status, body)
	}
	if !asleep(s) {
		t.Fatal("counts as awake though it did not start")
	}
	// The next visitor tries again.
	box.failStart = nil
	if resp, body := visit(t, front, "/"); resp.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("got %s %q", resp.Status, body)
	}
}

func TestWakingPage(t *testing.T) {
	w := httptest.NewRecorder()
	proxy.WriteWakingPage(w)
	if body := w.Body.String(); w.Code != http.StatusServiceUnavailable || !strings.Contains(body, "Waking up") ||
		!strings.Contains(body, `http-equiv="refresh"`) || strings.Contains(body, "{{") {
		t.Fatalf("%d %s", w.Code, body)
	}
}

// A backup that holds the app is neither stopped nor started under it.
func TestSleepAndPauses(t *testing.T) {
	s, box, c, front := newSleeper(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	c.forward(idleFor)
	s.Pauses.Pause("web", "backup")
	if s.Check(t.Context()); asleep(s) {
		t.Fatal("put to sleep during a backup")
	}
	s.Pauses.Resume("web")
	s.Check(t.Context())
	s.Pauses.Pause("web", "backup")
	time.AfterFunc(300*time.Millisecond, func() {
		if starts, _ := box.counts(); starts != 0 {
			t.Error("started during a backup")
		}
		s.Pauses.Resume("web")
	})
	if resp, body := visit(t, front, "/"); resp.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("got %s %q", resp.Status, body)
	}
}

func TestSleepHold(t *testing.T) {
	s, _, c, _ := newSleeper(t, func(http.ResponseWriter, *http.Request) {})
	c.forward(idleFor)
	s.Check(t.Context())
	release, err := s.Hold(t.Context(), "web")
	if err != nil || asleep(s) {
		t.Fatalf("a shell did not wake it: %v", err)
	}
	c.forward(5 * idleFor)
	if s.Check(t.Context()); asleep(s) {
		t.Fatal("asleep with a shell open")
	}
	release()
	release()
	c.forward(idleFor)
	if s.Check(t.Context()); !asleep(s) {
		t.Fatal("awake after the shell closed")
	}
	if release, err := s.Hold(t.Context(), "other"); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
}

// sleepHarness is a harness whose app may sleep, served at web.test.
func sleepHarness(t *testing.T) (*harness, *clock, func()) {
	h, c := newHarness(), newClock()
	h.w.Network = "dokforge"
	file := filepath.Join(t.TempDir(), "asleep.json")
	restart := func() {
		h.w.Sleep = &Sleeper{Runtime: h.rt, Log: h.w.Log, Now: c.now, File: file,
			Probe: func(context.Context, ProbeTarget) error { return nil }}
		h.w.Sleep.Load()
	}
	restart()
	return h, c, restart
}

func (h *harness) sleepy(gen, deploy uint64, spec workload.Spec, idle time.Duration) {
	h.routed(gen, deploy, spec)
	h.desired.Sleep = map[string]time.Duration{}
	if idle > 0 {
		h.desired.Sleep[spec.Name] = idle
	}
}

func (h *harness) state() agentv1.WorkloadState { return h.status.GetWorkloads()[0].GetState() }

const (
	stateRunning = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
	stateAsleep  = agentv1.WorkloadState_WORKLOAD_STATE_ASLEEP
)

func TestReconcilerLeavesSleepingApp(t *testing.T) {
	h, c, restart := sleepHarness(t)
	h.sleepy(1, 1, web("nginx"), idleFor)
	for range 2 {
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
	}
	c.forward(idleFor)
	h.w.Sleep.Check(t.Context())
	h.rt.takeCalls()
	for range 2 {
		if err := h.pass(t); err != nil || h.state() != stateAsleep {
			t.Fatalf("state %v, %v", h.state(), err)
		}
	}
	if st := h.status.GetWorkloads()[0]; st.GetSpecHash() != web("nginx").Hash() || st.GetSleep().GetAsleepSince() == 0 || h.w.Serving("web") == "" {
		t.Fatalf("status %v, serving %q", st, h.w.Serving("web"))
	}

	// It sleeps on when the agent restarts.
	restart()
	if err := h.pass(t); err != nil || h.state() != stateAsleep {
		t.Fatalf("after a restart: state %v, %v", h.state(), err)
	}
	assertCalls(t, h.rt.takeCalls())

	// Started by hand, it is awake.
	if err := h.rt.StartContainer(t.Context(), "c01"); err != nil {
		t.Fatal(err)
	}
	if err := h.pass(t); err != nil || h.state() != stateRunning {
		t.Fatalf("started by hand: state %v, %v", h.state(), err)
	}

	// Switched off, it wakes and stays awake.
	c.forward(idleFor)
	h.w.Sleep.Check(t.Context())
	restart()
	h.rt.takeCalls()
	h.sleepy(2, 1, web("nginx"), 0)
	if err := h.pass(t); err != nil || h.state() != stateRunning {
		t.Fatalf("switched off: state %v, %v", h.state(), err)
	}
	assertCalls(t, h.rt.takeCalls(), "start c01")
	c.forward(5 * idleFor)
	h.w.Sleep.Check(t.Context())
	assertCalls(t, h.rt.takeCalls())
}

func TestDeployWakesSleepingApp(t *testing.T) {
	h, c, _ := sleepHarness(t)
	h.sleepy(1, 1, web("nginx"), idleFor)
	_ = h.pass(t)
	_ = h.pass(t)
	sleep := func() {
		t.Helper()
		c.forward(idleFor)
		h.w.Sleep.Check(t.Context())
	}
	sleep()
	h.rt.takeCalls()

	// A version that fails leaves the old one, awake, and it stays so.
	h.probe = func(ProbeTarget) error { return errors.New("broken") }
	bad := web("broken")
	bad.Health = &workload.HealthCheck{TimeoutSeconds: 1}
	h.sleepy(2, 2, bad, idleFor)
	if err := h.pass(t); err == nil {
		t.Fatal("the deploy did not fail")
	}
	if got := h.rt.takeCalls(); got[0] != "start c01" {
		t.Fatalf("calls %q; want the old version woken first", got)
	}
	if h.state() != stateRunning || h.w.Serving("web") != h.rt.containers["c01"].Name() {
		t.Fatalf("state %v, serving %q", h.state(), h.w.Serving("web"))
	}
	sleep()
	assertCalls(t, h.rt.takeCalls())

	// The next good one takes over, and may sleep.
	h.probe = nil
	h.sleepy(3, 3, web("nginx:2"), idleFor)
	_ = h.pass(t)
	_ = h.pass(t)
	h.rt.takeCalls()
	sleep()
	if err := h.pass(t); err != nil || h.state() != stateAsleep {
		t.Fatalf("state %v, %v", h.state(), err)
	}
	assertCalls(t, h.rt.takeCalls(), "stop c03")

	// Moving to another server, it stays stopped whoever visits.
	h.desired.Stopped = map[string]string{"web": "It is being moved."}
	if err := h.pass(t); err != nil || h.w.Sleep.Asleep("web", h.rt.containers["c03"].Name()) {
		t.Fatalf("still counts as asleep while it moves: %v", err)
	}
	assertCalls(t, h.rt.takeCalls())
}

func TestProxySendsSleepersThroughAgent(t *testing.T) {
	h := newProxyHarness(t)
	h.workload("web", "dokforge", "10.0.0.9")
	h.route("web.example.com")
	h.p.Sleep = &Sleeper{Runtime: h.rt, Log: h.p.Log}
	h.desired.Sleep = map[string]time.Duration{"default-web": idleFor}
	h.p.Serving = func(string) string { return "web" }
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	cfg := h.loader.last()
	for _, want := range []string{`"dial": "unix//run/dokforge/sleep.sock"`, `"dial": "default-web:8080"`, `"policy": "first"`} {
		if !strings.Contains(cfg, want) {
			t.Errorf("no %s in %s", want, cfg)
		}
	}
	if to := h.p.Sleep.hosts["web.example.com"]; to.workload != "default-web" || h.p.Sleep.apps["default-web"].ip != "10.0.0.9" {
		t.Fatalf("hosts %v", h.p.Sleep.hosts)
	}
	// Another container takes over without a reload, and so does sleep.
	loads := h.loader.loads()
	h.workload("web2", "dokforge", "10.0.0.10")
	h.p.Serving = func(string) string { return "web2" }
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if a := h.p.Sleep.apps["default-web"]; a.ip != "10.0.0.10" || a.container != "web2" || h.loader.loads() != loads {
		t.Fatalf("app %+v after %d loads, before %d", a, h.loader.loads(), loads)
	}
	// Without the setting, Caddy reaches it itself.
	h.desired.Sleep = nil
	if err := h.pass(t); err != nil || strings.Contains(h.loader.last(), "sleep.sock") {
		t.Fatalf("%v: %s", err, h.loader.last())
	}
}

func TestSleeperFailureSaysWhatWentWrong(t *testing.T) {
	s := &Sleeper{apps: map[string]*sleepApp{"web": {name: "web", asleep: time.Unix(1, 0)}}}
	for _, c := range []struct {
		err    error
		failed bool
	}{{nil, false}, {errPaused, false}, {errors.New("start: no such image"), true}} {
		s.apps["web"].err = c.err
		if got := s.failure("web"); (got != "") != c.failed {
			t.Errorf("%v: %q", c.err, got)
		}
	}
}
