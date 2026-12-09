package reconcile

import (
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
	"strconv"
	"strings"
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
