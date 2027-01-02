package reconcile

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestProxyAgainstRealDocker runs a real Caddy in front of a real web server
// and fetches a page through it over HTTPS. It runs when
// DOKFORGE_DOCKER_TESTS=1, as CI sets; it pulls busybox and caddy.
func TestProxyAgainstRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("docker: %v", err)
	}

	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	nodeID := "test-" + suffix
	network := "dokforge-test-" + suffix
	dir := t.TempDir() // before the cleanup below, so it is removed after it
	t.Cleanup(func() {
		bg := context.Background()
		for _, labels := range []map[string]string{{LabelNode: nodeID}, {LabelProxy: nodeID}} {
			cs, err := client.ListContainers(bg, labels)
			if err != nil {
				t.Errorf("cleanup: %v", err)
				continue
			}
			for _, c := range cs {
				_ = client.RemoveContainer(bg, c.ID)
			}
		}
		if err := client.RemoveNetwork(bg, network); err != nil {
			t.Errorf("cleanup network: %v", err)
		}
	})

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	httpPort, httpsPort := freePort(t), freePort(t)
	app := "it-" + suffix
	desired := Desired{Known: true, Generation: 1, Workloads: []workload.Spec{{
		Name:    app,
		Image:   "busybox:1.37",
		Command: []string{"sh", "-c", "mkdir -p /www && echo hello-dokforge > /www/index.html && exec httpd -f -p 8080 -h /www"},
	}}}
	route := func(domains ...string) {
		desired.Routes = nil
		for _, d := range domains {
			desired.Routes = append(desired.Routes, &agentv1.Route{Domain: d, Workload: app, Port: 8080})
		}
	}
	w := &Workloads{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Network: network, Log: log, StopTimeout: time.Second, PullTimeout: 2 * time.Minute,
	}
	var status *agentv1.ProxyStatus
	p := &Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Dir: dir, Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: httpPort, HTTPSPort: httpsPort,
		OnStatus: func(st *agentv1.ProxyStatus) { status = st },
		Log:      log, PullTimeout: 2 * time.Minute,
	}
	pass := func() {
		t.Helper()
		if err := errors.Join(w.Reconcile(ctx), p.Reconcile(ctx)); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
			t.Fatalf("proxy status = %v", status)
		}
	}

	first := app + ".localhost"
	route(first)
	pass()
	expectPage(ctx, t, httpsPort, first)

	// HTTP redirects to HTTPS.
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(httpPort)+"/", nil)
	req.Host = first
	resp, err := plain.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 3 || !strings.HasPrefix(resp.Header.Get("Location"), "https://"+first) {
		t.Fatalf("http: %s, Location %q; want a redirect to https", resp.Status, resp.Header.Get("Location"))
	}

	// A route change is a reload: the proxy container stays.
	before, _ := client.ListContainers(ctx, map[string]string{LabelProxy: nodeID})
	second := "two-" + app + ".localhost"
	route(first, second)
	pass()
	expectPage(ctx, t, httpsPort, second)
	after, _ := client.ListContainers(ctx, map[string]string{LabelProxy: nodeID})
	if len(before) != 1 || len(after) != 1 || before[0].ID != after[0].ID {
		t.Fatalf("proxy containers before %v, after %v; want the same one", ids(before), ids(after))
	}

	// A new agent (restart) reloads into the running proxy without
	// replacing it.
	p2 := &Proxy{
		Runtime: p.Runtime, NodeID: p.NodeID, Desired: p.Desired,
		Dir: p.Dir, Name: p.Name, Volume: p.Volume, Network: p.Network,
		HTTPPort: p.HTTPPort, HTTPSPort: p.HTTPSPort, Log: p.Log, PullTimeout: p.PullTimeout,
	}
	if err := p2.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile after agent restart: %v", err)
	}
	expectPage(ctx, t, httpsPort, first)

	// Caddy has a certificate for the one name, and refuses the other; and it
	// can start over with the configuration it runs.
	if has, known := p2.hasCertificate(ctx, first); !has || !known {
		t.Errorf("certificate of %s: %v, known %v", first, has, known)
	}
	if has, known := p2.hasCertificate(ctx, "elsewhere.example.com"); has || !known {
		t.Errorf("certificate of a domain without one: %v, known %v", has, known)
	}
	p2.startOver.Store(true)
	if err := p2.Reconcile(ctx); err != nil {
		t.Fatalf("start over: %v", err)
	}
	expectPage(ctx, t, httpsPort, first)
}

// expectPage fetches https://domain/ through the proxy on port until it
// serves the test page; the certificate may take a moment.
func expectPage(ctx context.Context, t *testing.T, port int, domain string) {
	t.Helper()
	expectBody(ctx, t, port, domain, "hello-dokforge")
}

// edgeClient talks HTTPS to the proxy on port, whatever the URL's host.
func edgeClient(port int, domain string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			// The certificate comes from Caddy's own CA for .localhost names.
			TLSClientConfig: &tls.Config{ServerName: domain, InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, "127.0.0.1:"+strconv.Itoa(port))
			},
		},
	}
}

// expectBody fetches https://domain/ until it answers want.
func expectBody(ctx context.Context, t *testing.T, port int, domain, want string) {
	t.Helper()
	c := edgeClient(port, domain)
	deadline := time.Now().Add(90 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		resp, err := c.Get("https://" + domain + "/")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == want {
				return
			}
			last = fmt.Sprintf("%s: %q", resp.Status, body)
		} else {
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			t.Fatalf("https://%s: %v (last: %s)", domain, ctx.Err(), last)
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.Fatalf("https://%s never answered %q; last: %s", domain, want, last)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func ids(cs []docker.Container) []string {
	var out []string
	for _, c := range cs {
		out = append(out, short(c.ID))
	}
	return out
}

// TestProxyReloadKeepsConnections opens fresh HTTPS connections to a real
// Caddy as fast as it can, over HTTP/2 and HTTP/1.1, and keeps slow requests
// in flight, while the agent changes the proxy's routes.
//
// A blue/green switch must not fail a single request: it changes only the
// addresses Caddy looks the route's containers up to, and no reload happens.
//
// A domain change does reload Caddy. Caddy binds new SO_REUSEPORT sockets on
// every load and closes the old ones. Without net.ipv4.tcp_migrate_req (see
// migrateSysctl) the kernel resets the connections still queued on the old
// sockets, so a client fails in the middle of its TLS handshake. The test
// runs the proxy without the setting, which only reports what failed, and
// then as the agent runs it. One failure is left: Go's net/http closes an
// HTTP/1.1 connection without an answer when it reads the request after the
// old server began to shut down. This is why switches must not reload (see
// docs/adr/0005-edge-proxy-and-tls.md). The domain-change phases report it
// without counting it.
//
// Even with the setting, now and then one connection of thousands is reset
// during a domain change (seen three times on CI by December 2026; why is not
// established). maxReset allows for that; without the setting CI counts more.
// A switch still may not lose one.
//
// It runs when DOKFORGE_DOCKER_TESTS=1, as CI sets.
func TestProxyReloadKeepsConnections(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("docker: %v", err)
	}

	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	nodeID := "test-" + suffix
	network := "dokforge-test-" + suffix
	dir := t.TempDir()
	t.Cleanup(func() {
		bg := context.Background()
		for _, labels := range []map[string]string{{LabelNode: nodeID}, {LabelProxy: nodeID}} {
			cs, err := client.ListContainers(bg, labels)
			if err != nil {
				t.Errorf("cleanup: %v", err)
				continue
			}
			for _, c := range cs {
				_ = client.RemoveContainer(bg, c.ID)
			}
		}
		if err := client.RemoveNetwork(bg, network); err != nil {
			t.Errorf("cleanup network: %v", err)
		}
	})

	// Two copies of an app, blue and green, answer / at once with their
	// colour and /cgi-bin/slow after 300ms.
	app := func(name, colour string) workload.Spec {
		return workload.Spec{Name: name, Image: "busybox:1.37", Command: []string{"sh", "-c", `mkdir -p /www/cgi-bin && echo ` + colour + ` > /www/index.html &&
printf '#!/bin/sh\nsleep 0.3\nprintf "Content-Type: text/plain\\r\\n\\r\\nslow\\n"\n' > /www/cgi-bin/slow &&
chmod +x /www/cgi-bin/slow && exec httpd -f -p 8080 -h /www`}}
	}
	blue, green := "blue-"+suffix, "green-"+suffix
	steady := "steady-" + suffix + ".localhost"
	other := "other-" + suffix + ".localhost"
	desired := Desired{Known: true, Generation: 1, Workloads: []workload.Spec{app(blue, "blue"), app(green, "green")}}
	// route serves steady from blue's route, and other too if asked: a
	// domain change.
	route := func(withOther bool) {
		desired.Routes = []*agentv1.Route{{Domain: steady, Workload: blue, Port: 8080}}
		if withOther {
			desired.Routes = append(desired.Routes, &agentv1.Route{Domain: other, Workload: blue, Port: 8080})
		}
	}
	route(false)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := &Workloads{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Network: network, Log: log, StopTimeout: time.Second, PullTimeout: 2 * time.Minute,
	}
	// blue's route is served by green's container when greenServes is
	// set, as after a rollout.
	var greenServes atomic.Bool
	httpsPort := freePort(t)
	p := &Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Dir: dir, Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: freePort(t), HTTPSPort: httpsPort,
		Serving: func(name string) string {
			if name == blue && greenServes.Load() {
				name = green
			}
			return w.Serving(name)
		},
		Log: log, PullTimeout: 2 * time.Minute,
	}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile workloads: %v", err)
	}

	kernel := kernelMigrates
	t.Cleanup(func() { kernelMigrates = kernel })
	for _, phase := range []struct {
		name      string
		migrate   bool
		blueGreen bool
	}{
		{"domain changes without tcp_migrate_req", false, false},
		{"domain changes with tcp_migrate_req", true, false},
		{"blue/green switches", true, true},
	} {
		name := phase.name
		if phase.migrate && !kernel() {
			t.Logf("%s: this kernel lacks tcp_migrate_req", name)
			continue
		}
		// A changed setting replaces the proxy container.
		kernelMigrates = func() bool { return phase.migrate }
		greenServes.Store(false)
		route(false)
		if err := p.Reconcile(ctx); err != nil {
			t.Fatalf("%s: reconcile: %v", name, err)
		}
		expectBody(ctx, t, httpsPort, steady, "blue")
		cs, err := client.ListContainers(ctx, map[string]string{LabelProxy: nodeID})
		if err != nil || len(cs) != 1 {
			t.Fatalf("%s: proxy containers: %v, %v", name, cs, err)
		}
		details, err := client.InspectContainer(ctx, cs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := exec.CommandContext(ctx, "docker", "exec", cs[0].ID, "cat", "/proc/sys/net/ipv4/tcp_migrate_req").CombinedOutput()
		setting := strings.TrimSpace(string(out))
		t.Logf("%s: the proxy's net.ipv4.tcp_migrate_req = %s", name, setting)
		if phase.migrate && setting != "1" {
			t.Errorf("%s: net.ipv4.tcp_migrate_req = %q in the proxy, want 1", name, setting)
		}

		reloads, pause := 40, 50*time.Millisecond
		change := func(i int) {
			route(i%2 == 0)
			before := p.loaded
			if err := p.Reconcile(ctx); err != nil {
				t.Errorf("%s: reconcile: %v", name, err)
			}
			if bytes.Equal(before, p.loaded) {
				t.Errorf("%s: change %d did not reload Caddy", name, i)
			}
		}
		if phase.blueGreen {
			// The switch reaches requests within proxy.LookupRefresh.
			greenServes.Store(true)
			if err := p.Switch(ctx); err != nil {
				t.Fatalf("%s: switch: %v", name, err)
			}
			expectBody(ctx, t, httpsPort, steady, "green")
			greenServes.Store(false)
			if err := p.Switch(ctx); err != nil {
				t.Fatalf("%s: switch: %v", name, err)
			}
			expectBody(ctx, t, httpsPort, steady, "blue")
			// Switch faster than Caddy looks up again, and slower.
			reloads, pause = 16, proxy.LookupRefresh*3/4
			change = func(i int) {
				greenServes.Store(i%2 == 0)
				before := p.loaded
				if err := p.Reconcile(ctx); err != nil {
					t.Errorf("%s: reconcile: %v", name, err)
				}
				if !bytes.Equal(before, p.loaded) {
					t.Errorf("%s: switch %d reloaded Caddy", name, i)
				}
			}
		}
		failures, failed, answered := hammerReloads(t, map[string]string{
			"published": "127.0.0.1:" + strconv.Itoa(httpsPort),
			"direct":    net.JoinHostPort(details.IP(network), "443"),
		}, steady, reloads, pause, phase.blueGreen, change)
		t.Logf("%s: %d requests answered, %d failures counted", name, answered, failed)
		for _, f := range failures {
			t.Logf("%s: %s", name, f)
		}
		const maxReset = 2
		allowed := int64(0)
		if !phase.blueGreen {
			allowed = maxReset
		}
		if phase.migrate && failed > allowed {
			t.Errorf("%s: %d of %d requests failed, at most %d may", name, failed, failed+answered, allowed)
		}
	}
}

// hammerReloads makes new HTTPS connections to each address as fast as it
// can, for / and for the slow page, over HTTP/2 as browsers and curl do and
// over HTTP/1.1. Meanwhile change(i) runs the given number of times, with
// pause between runs. It returns what failed, summed up; how many failures
// count; and how many requests were answered.
//
// Unless every failure counts, one kind is left out: Go's net/http closes
// an HTTP/1.1 connection without an answer when it reads the request after
// the server began to shut down, as Caddy's old servers do at the end of
// every reload.
func hammerReloads(t *testing.T, targets map[string]string, sni string, changes int, pause time.Duration, all bool, change func(i int)) ([]string, int64, int64) {
	t.Helper()
	type failure struct {
		at                         time.Time
		target, proto, path, phase string
		err                        error
	}
	var answered atomic.Int64
	var mu sync.Mutex
	var failures []failure
	stop := make(chan struct{})
	var wg sync.WaitGroup
	type client struct{ proto, path string }
	clients := []client{
		{"h2", "/"}, {"h2", "/"}, {"h2", "/"}, {"h2", "/"}, {"h2", "/cgi-bin/slow"}, {"h2", "/cgi-bin/slow"},
		{"http/1.1", "/"}, {"http/1.1", "/"}, {"http/1.1", "/cgi-bin/slow"},
	}
	for name, addr := range targets {
		for _, c := range clients {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					began := time.Now()
					phase, err := edgeAttempt(addr, sni, c.proto, c.path)
					if err == nil {
						answered.Add(1)
						continue
					}
					mu.Lock()
					failures = append(failures, failure{began, name, c.proto, c.path, phase, err})
					mu.Unlock()
				}
			}()
		}
	}
	var starts []time.Time
	for i := range changes {
		starts = append(starts, time.Now())
		change(i)
		time.Sleep(pause)
	}
	time.Sleep(time.Second)
	close(stop)
	wg.Wait()

	excused := func(f failure) bool { return !all && f.proto == "http/1.1" && f.phase == "response" }
	var counted int64
	kinds := map[string]int{}
	for _, f := range failures {
		kind := fmt.Sprintf("%s %s %s %s: %v", f.target, f.proto, f.path, f.phase, f.err)
		if excused(f) {
			kind = "(not counted: read after shutdown began) " + kind
		} else {
			counted++
		}
		kinds[kind]++
	}
	var out []string
	for k, n := range kinds {
		out = append(out, fmt.Sprintf("%d of: %s", n, k))
	}
	slices.Sort(out)
	shown := 0
	for _, f := range failures {
		if shown == 10 || excused(f) {
			continue
		}
		shown++
		near := starts[0]
		for _, s := range starts {
			if s.Sub(f.at).Abs() < near.Sub(f.at).Abs() {
				near = s
			}
		}
		out = append(out, fmt.Sprintf("e.g. %s %s %s %s began %s from a change: %v", f.target, f.proto, f.path, f.phase, f.at.Sub(near), f.err))
	}
	return out, counted, answered.Load()
}

// edgeAttempt opens a connection to addr, makes a TLS handshake for sni
// offering proto, and one request for path on it, and says which step
// failed. Over HTTP/2 it uses Go's client, which retries a request the
// server refused unanswered, as browsers and curl do. They also connect again
// when a new connection closes before they sent a request on it, which an old
// server does to one that arrives as it stops; Go's client gives up then, so
// this connects again for it, once.
func edgeAttempt(addr, sni, proto, path string) (string, error) {
	phase, err := edgeTry(addr, sni, proto, path)
	if err != nil && strings.Contains(err.Error(), "http2: client conn could not be established") {
		return edgeTry(addr, sni, proto, path)
	}
	return phase, err
}

func edgeTry(addr, sni, proto, path string) (string, error) {
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 5 * time.Second}
		return d.DialContext(ctx, network, addr)
	}
	if proto == "h2" {
		tr := &http.Transport{
			DialContext:       dial,
			TLSClientConfig:   &tls.Config{ServerName: sni, InsecureSkipVerify: true},
			ForceAttemptHTTP2: true,
		}
		defer tr.CloseIdleConnections()
		resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get("https://" + sni + path)
		if err != nil {
			return "request", err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != 2 {
			return "protocol", fmt.Errorf("answered over %s", resp.Proto)
		}
		if resp.StatusCode != http.StatusOK {
			return "status", fmt.Errorf("%s", resp.Status)
		}
		return "", nil
	}

	conn, err := dial(context.Background(), "tcp", "")
	if err != nil {
		return "dial", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	tc := tls.Client(conn, &tls.Config{ServerName: sni, InsecureSkipVerify: true, NextProtos: []string{proto}})
	if err := tc.Handshake(); err != nil {
		return "handshake", err
	}
	if _, err := io.WriteString(tc, "GET "+path+" HTTP/1.1\r\nHost: "+sni+"\r\nConnection: close\r\n\r\n"); err != nil {
		return "request", err
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		return "response", err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "status", fmt.Errorf("%s", resp.Status)
	}
	return "", nil
}

// cleaned is a Docker that somebody cleans up just before a container starts:
// the network that nothing is on yet goes.
type cleaned struct {
	*docker.Client
	network string
	times   int
}

func (c *cleaned) StartContainer(ctx context.Context, id string) error {
	if c.times > 0 {
		c.times--
		if err := c.RemoveNetwork(ctx, c.network); err != nil {
			return fmt.Errorf("the clean-up: %w", err)
		}
	}
	return c.Client.StartContainer(ctx, id)
}

// A clean-up that deletes the proxy's network while nothing is on it does not
// keep the proxy from starting: neither a new one, nor one that was stopped.
func TestProxyStartsDuringARealCleanUp(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	rt := &cleaned{Client: client, network: "dokforge-test-" + suffix, times: 1}
	p := &Proxy{
		Runtime: rt, NodeID: "test-" + suffix, Desired: func() Desired { return Desired{Known: true, Generation: 1} },
		Dir: t.TempDir(), Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: rt.network,
		HTTPPort: freePort(t), HTTPSPort: freePort(t), PullTimeout: 2 * time.Minute,
		OnStatus: func(*agentv1.ProxyStatus) {}, Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}
	proxies := func() []docker.Container {
		t.Helper()
		cs, err := client.ListContainers(context.Background(), map[string]string{LabelProxy: p.NodeID})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	t.Cleanup(func() {
		for _, c := range proxies() {
			_ = client.RemoveContainer(context.Background(), c.ID)
		}
		_ = client.RemoveNetwork(context.Background(), rt.network)
		_ = client.RemoveVolume(context.Background(), p.Volume)
	})
	runs := func(when string) docker.Container {
		t.Helper()
		if err := p.Reconcile(ctx); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		cs := proxies()
		if len(cs) != 1 || !cs[0].Running() || rt.times != 0 {
			t.Fatalf("%s: %v, and %d clean-ups to come", when, cs, rt.times)
		}
		return cs[0]
	}
	first := runs("as it is made")
	if err := client.StopContainer(ctx, first.ID, time.Second); err != nil {
		t.Fatal(err)
	}
	rt.times = 1
	if again := runs("as it is started again"); again.ID == first.ID {
		t.Error("it runs without its network")
	}
}
