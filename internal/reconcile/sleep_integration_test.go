package reconcile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/uptime"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestSleepAgainstRealDocker puts a real app behind a real Caddy to sleep,
// and has many visitors wake it at once: none may get an error.
func TestSleepAgainstRealDocker(t *testing.T) {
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
	nodeID, network := "test-"+suffix, "dokforge-test-"+suffix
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

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	httpsPort := freePort(t)
	app := "it-" + suffix
	domain := app + ".localhost"
	desired := Desired{Known: true, Generation: 1,
		Workloads: []workload.Spec{{Name: app, Image: "busybox:1.37",
			// It takes a second to be ready, as apps do.
			Command: []string{"sh", "-c", "sleep 1; mkdir -p /www && echo hello-dokforge > /www/index.html && exec httpd -f -p 8080 -h /www"}}},
		Routes: []*agentv1.Route{{Domain: domain, Workload: app, Port: 8080}},
		Sleep:  map[string]time.Duration{app: 2 * time.Second},
	}
	sleeper := &Sleeper{Runtime: client, File: filepath.Join(dir, "asleep.json"), StopTimeout: time.Second, Log: log}
	ln, err := sleeper.Listen(filepath.Join(dir, "proxy"))
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	serveCtx, stopServing := context.WithCancel(ctx)
	defer stopServing()
	go func() { served <- sleeper.Serve(serveCtx, ln) }()
	w := &Workloads{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Network: network, Log: log, StopTimeout: time.Second, PullTimeout: 2 * time.Minute, Sleep: sleeper,
	}
	p := &Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired }, Serving: w.Serving, Sleep: sleeper,
		Dir: filepath.Join(dir, "proxy"), Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: freePort(t), HTTPSPort: httpsPort, Log: log, PullTimeout: 2 * time.Minute,
	}
	pass := func() {
		t.Helper()
		if err := errors.Join(w.Reconcile(ctx), p.Reconcile(ctx)); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
	}
	pass()
	pass() // the first one deployed it, and from this one on it may sleep
	expectPage(ctx, t, httpsPort, domain)

	running := func() bool {
		t.Helper()
		d, err := client.InspectContainer(ctx, w.Serving(app))
		if err != nil {
			t.Fatal(err)
		}
		return d.State.Running
	}
	get := func(agent string) (*http.Response, string, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+"/", nil)
		req.Header.Set("User-Agent", agent)
		c := edgeClient(httpsPort, domain)
		c.Timeout = 30 * time.Second
		resp, err := c.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp, strings.TrimSpace(string(body)), err
	}
	for round := range 3 {
		time.Sleep(2500 * time.Millisecond)
		sleeper.Check(ctx)
		pass()
		if running() {
			t.Fatalf("round %d: still running after nobody came", round)
		}
		if resp, _, err := get(uptime.AgentPrefix + "test"); err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get(uptime.AsleepHeader) == "" || running() {
			t.Fatalf("round %d: an uptime check got %v, %v", round, resp, err)
		}
		var wg sync.WaitGroup
		for i := range 25 {
			wg.Go(func() {
				resp, body, err := get("visitor")
				if err != nil || resp.StatusCode != http.StatusOK || body != "hello-dokforge" {
					t.Errorf("round %d: visitor %d got %v %q, %v", round, i, resp, body, err)
				}
			})
		}
		wg.Wait()
		pass()
	}
	t.Logf("last wake: %d ms", sleeper.status(app).GetWakeMillis())

	// While the agent is away, Caddy reaches an app that is awake by itself.
	stopServing()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if resp, body, err := get("visitor"); err != nil || resp.StatusCode != http.StatusOK || body != "hello-dokforge" {
		t.Fatalf("without the agent: %v %q, %v", resp, body, err)
	}
}
