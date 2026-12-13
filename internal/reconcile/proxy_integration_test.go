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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/workload"
)

// TestProxyAgainstRealDocker runs a real Caddy in front of a real web server
// and fetches a page through it over HTTPS. It runs when
// SLIPWAY_DOCKER_TESTS=1, as CI sets; it pulls busybox and caddy.
func TestProxyAgainstRealDocker(t *testing.T) {
	if os.Getenv("SLIPWAY_DOCKER_TESTS") != "1" {
		t.Skip("set SLIPWAY_DOCKER_TESTS=1 to run against the local Docker daemon")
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
	network := "slipway-test-" + suffix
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
		Command: []string{"sh", "-c", "mkdir -p /www && echo hello-slipway > /www/index.html && exec httpd -f -p 8080 -h /www"},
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
		Dir: dir, Name: "slipway-proxy-" + suffix, Volume: "slipway-proxy-test-" + suffix, Network: network,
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
	p2 := *p
	p2.loaded, p2.loadedInto, p2.Admin = nil, "", nil
	if err := p2.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile after agent restart: %v", err)
	}
	expectPage(ctx, t, httpsPort, first)
}

// expectPage fetches https://domain/ through the proxy on port until it
// serves the test page; the certificate may take a moment.
func expectPage(ctx context.Context, t *testing.T, port int, domain string) {
	t.Helper()
	expectBody(ctx, t, port, domain, "hello-slipway")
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

// TestProxyReloadKeepsHandshakes opens fresh HTTPS connections to a real
// Caddy as fast as it can while the agent reloads its routes, as a
// blue/green switch does, and not one of them may fail. Caddy binds a new
// SO_REUSEPORT socket on every load and closes the old one, and the kernel
// resets the connections still queued on a closed socket unless they can
// move to the new one. It runs when SLIPWAY_DOCKER_TESTS=1, as CI sets.
func TestProxyReloadKeepsHandshakes(t *testing.T) {
	if os.Getenv("SLIPWAY_DOCKER_TESTS") != "1" {
		t.Skip("set SLIPWAY_DOCKER_TESTS=1 to run against the local Docker daemon")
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
	network := "slipway-test-" + suffix
	dir := t.TempDir()
	t.Cleanup(func() {
		bg := context.Background()
		cs, err := client.ListContainers(bg, map[string]string{LabelProxy: nodeID})
		if err != nil {
			t.Errorf("cleanup: %v", err)
		}
		for _, c := range cs {
			_ = client.RemoveContainer(bg, c.ID)
		}
		if err := client.RemoveNetwork(bg, network); err != nil {
			t.Errorf("cleanup network: %v", err)
		}
	})

	// The routes' upstreams need not exist: any HTTP answer, a 502
	// included, means the connection and its handshake went through.
	steady := "steady-" + suffix + ".localhost"
	moving := "moving-" + suffix + ".localhost"
	desired := Desired{Known: true, Generation: 1}
	route := func(upstream string) {
		desired.Routes = []*agentv1.Route{
			{Domain: steady, Workload: "steady-" + suffix, Port: 80},
			{Domain: moving, Workload: upstream, Port: 80},
		}
	}
	route("blue-" + suffix)
	httpsPort := freePort(t)
	p := &Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Dir: dir, Name: "slipway-proxy-" + suffix, Volume: "slipway-proxy-test-" + suffix, Network: network,
		HTTPPort: freePort(t), HTTPSPort: httpsPort,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), PullTimeout: 2 * time.Minute,
	}
	if err := p.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// Wait for the certificate from Caddy's own CA.
	c := edgeClient(httpsPort, steady)
	c.Transport.(*http.Transport).DisableKeepAlives = true
	deadline := time.Now().Add(90 * time.Second)
	for {
		resp, err := c.Get("https://" + steady + "/")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("https://%s never answered: %v", steady, err)
		}
		time.Sleep(500 * time.Millisecond)
	}

	// Both through the port Docker publishes, as clients come, and
	// straight to the container, without Docker's proxy in between.
	cs, err := client.ListContainers(ctx, map[string]string{LabelProxy: nodeID})
	if err != nil || len(cs) != 1 {
		t.Fatalf("proxy containers: %v, %v", cs, err)
	}
	details, err := client.InspectContainer(ctx, cs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, "docker", "exec", cs[0].ID, "cat", "/proc/sys/net/ipv4/tcp_migrate_req").CombinedOutput(); err == nil {
		t.Logf("net.ipv4.tcp_migrate_req in the proxy = %s", strings.TrimSpace(string(out)))
	} else {
		t.Logf("net.ipv4.tcp_migrate_req in the proxy: %v: %s", err, out)
	}
	targets := map[string]string{
		"published": "127.0.0.1:" + strconv.Itoa(httpsPort),
		"direct":    net.JoinHostPort(details.IP(network), "443"),
	}

	// Every attempt is a new connection and a new handshake.
	type failure struct {
		at            time.Time
		target, phase string
		err           error
	}
	var ok atomic.Int64
	var mu sync.Mutex
	var failures []failure
	var slowest time.Duration
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for name, addr := range targets {
		for range 8 {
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
					phase, err := edgeAttempt(addr, steady)
					took := time.Since(began)
					mu.Lock()
					if err != nil {
						failures = append(failures, failure{began, name, phase, err})
					} else {
						ok.Add(1)
						slowest = max(slowest, took)
					}
					mu.Unlock()
				}
			}()
		}
	}

	const reloads = 40
	type window struct{ from, to time.Time }
	var windows []window
	for i := range reloads {
		color := "blue-"
		if i%2 == 0 {
			color = "green-"
		}
		route(color + suffix)
		before := p.loaded
		from := time.Now()
		if err := p.Reconcile(ctx); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("reconcile %d: %v", i, err)
		}
		windows = append(windows, window{from, time.Now()})
		if bytes.Equal(before, p.loaded) {
			t.Fatalf("reload %d did not change the configuration", i)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	close(stop)
	wg.Wait()

	t.Logf("%d attempts answered, %d failed, during %d reloads; slowest answer %s", ok.Load(), len(failures), reloads, slowest)
	if len(failures) == 0 {
		if ok.Load() < reloads {
			t.Fatalf("only %d attempts answered; the hammer did not run", ok.Load())
		}
		return
	}
	// Where and when they failed, relative to the reload they came nearest.
	kinds := map[string]int{}
	for _, f := range failures {
		kinds[f.target+" "+f.phase+": "+f.err.Error()]++
	}
	for k, n := range kinds {
		t.Logf("%5d of: %s", n, k)
	}
	for i, f := range failures {
		if i == 20 {
			break
		}
		near := windows[0]
		for _, w := range windows {
			if w.from.Sub(f.at).Abs() < near.from.Sub(f.at).Abs() {
				near = w
			}
		}
		t.Logf("%s %s %s: began %s after its nearest reload started (that load took %s): %v",
			f.at.Format("15:04:05.000"), f.target, f.phase, f.at.Sub(near.from), near.to.Sub(near.from), f.err)
	}
	t.Fatalf("%d of %d connections failed while Caddy reloaded", len(failures), int64(len(failures))+ok.Load())
}

// edgeAttempt opens a connection to addr, makes a TLS handshake for sni and
// one HTTP request, and says which step failed.
func edgeAttempt(addr, sni string) (string, error) {
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return "dial", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	tc := tls.Client(conn, &tls.Config{ServerName: sni, InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
	if err := tc.Handshake(); err != nil {
		return "handshake", err
	}
	if _, err := io.WriteString(tc, "GET / HTTP/1.1\r\nHost: "+sni+"\r\nConnection: close\r\n\r\n"); err != nil {
		return "request", err
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		return "response", err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return "", nil
}
