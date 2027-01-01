package reconcile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestRolloutAgainstRealDocker deploys versions of a web server behind a
// real Caddy, and checks that HTTPS traffic only ever reaches a version that
// passed its health check: a good release takes over without errors, and a
// broken one never gets a request. It runs when DOKFORGE_DOCKER_TESTS=1.
func TestRolloutAgainstRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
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
	httpsPort := freePort(t)
	app := "ro-" + suffix
	domain := app + ".localhost"
	page := func(body string) workload.Spec {
		return workload.Spec{Name: app, Image: "busybox:1.37", Command: []string{"sh", "-c",
			"mkdir -p /www && echo " + body + " > /www/index.html && exec httpd -f -p 8080 -h /www"}}
	}
	desired := Desired{Known: true, Routes: []*agentv1.Route{{Domain: domain, Workload: app, Port: 8080}}}
	deploy := func(n uint64, spec workload.Spec) {
		desired.Generation = n
		desired.Workloads = []workload.Spec{spec}
		desired.Deploys = map[string]uint64{app: n}
	}
	var status *agentv1.WorkloadStatus
	images := &pullCounter{Client: client}
	w := &Workloads{
		Runtime: images, NodeID: nodeID, Desired: func() Desired { return desired },
		Network: network, Log: log, StopTimeout: 5 * time.Second, PullTimeout: 2 * time.Minute,
		ProbeInterval: 200 * time.Millisecond,
		OnStatus:      func(r *agentv1.ReportStatusRequest) { status = r.GetWorkloads()[0] },
	}
	p := &Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Dir: dir, Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: freePort(t), HTTPSPort: httpsPort, Serving: w.Serving,
		Log: log, PullTimeout: 2 * time.Minute,
	}
	w.OnSwitch = p.Switch
	pass := func() error { return errors.Join(w.Reconcile(ctx), p.Reconcile(ctx)) }
	workloadContainers := func() int {
		cs, err := client.ListContainers(ctx, map[string]string{LabelNode: nodeID})
		if err != nil {
			t.Fatal(err)
		}
		return len(cs)
	}

	deploy(1, page("v1"))
	if err := pass(); err != nil {
		t.Fatal(err)
	}
	expectBody(ctx, t, httpsPort, domain, "v1")

	// A good release takes over with no failed request.
	watch := watchEdge(ctx, httpsPort, domain)
	deploy(2, page("v2"))
	if err := pass(); err != nil {
		t.Fatal(err)
	}
	expectBody(ctx, t, httpsPort, domain, "v2")
	if bad := watch.stop("v1", "v2"); len(bad) > 0 {
		t.Fatalf("during the v1 to v2 rollout the edge answered %q", bad)
	}
	if n := workloadContainers(); n != 1 {
		t.Fatalf("%d containers after the rollout, want 1", n)
	}
	v2 := page("v2").Hash()

	// A release that fails its health check never gets traffic, and is
	// removed. busybox httpd has no /healthz, so it answers 404.
	unhealthy := page("v3")
	unhealthy.Health = &workload.HealthCheck{Path: "/healthz", TimeoutSeconds: 5}
	watch = watchEdge(ctx, httpsPort, domain)
	deploy(3, unhealthy)
	err = pass()
	if err == nil || !strings.Contains(err.Error(), "did not pass within 5s") || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v", err)
	}
	if bad := watch.stop("v2"); len(bad) > 0 {
		t.Fatalf("during the failed v3 rollout the edge answered %q", bad)
	}
	if status.GetSpecHash() != v2 || status.GetFailedDeploy() != 3 || status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("status = %v", status)
	}
	if n := workloadContainers(); n != 1 {
		t.Fatalf("%d containers after the failed rollout, want 1", n)
	}

	// One that crashes fails at once.
	crash := workload.Spec{Name: app, Image: "busybox:1.37", Command: []string{"sh", "-c", "echo boom; exit 3"}}
	deploy(4, crash)
	// Docker may already have restarted it, so the exit code can be gone.
	if err := pass(); err == nil || !strings.Contains(err.Error(), "the container exited") {
		t.Fatalf("err = %v", err)
	}
	expectBody(ctx, t, httpsPort, domain, "v2")

	// Rolling back is a deploy of the earlier spec, whose image is already
	// here: nothing is pulled, and it takes seconds. Five of them are the old
	// container's time to stop; a busy test machine can double the rest.
	images.pulls = 0
	start := time.Now()
	deploy(5, page("v1"))
	if err := pass(); err != nil {
		t.Fatal(err)
	}
	expectBody(ctx, t, httpsPort, domain, "v1")
	if images.pulls > 0 {
		t.Fatal("the rollback pulled an image that was here")
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("rollback took %s", took)
	}
}

// pullCounter counts the images a node pulls.
type pullCounter struct {
	*docker.Client
	pulls int
}

func (c *pullCounter) PullImage(ctx context.Context, ref string) error {
	c.pulls++
	return c.Client.PullImage(ctx, ref)
}

func (c *pullCounter) PullImageAs(ctx context.Context, ref, auth string) error {
	c.pulls++
	return c.Client.PullImageAs(ctx, ref, auth)
}

// edgeWatch fetches a page through the edge over and over, recording what it
// answers, until stopped.
type edgeWatch struct {
	cancel  context.CancelFunc
	done    chan struct{}
	mu      sync.Mutex
	answers []string
}

func watchEdge(ctx context.Context, port int, domain string) *edgeWatch {
	ctx, cancel := context.WithCancel(ctx)
	w := &edgeWatch{cancel: cancel, done: make(chan struct{})}
	c := edgeClient(port, domain)
	go func() {
		defer close(w.done)
		for ctx.Err() == nil {
			answer := ""
			resp, err := c.Get("https://" + domain + "/")
			if err != nil {
				answer = "error: " + err.Error()
			} else {
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				answer = strings.TrimSpace(string(body))
				if resp.StatusCode != 200 {
					answer = resp.Status + " " + answer
				}
			}
			if ctx.Err() != nil {
				return // the request was cut short by stop
			}
			w.mu.Lock()
			w.answers = append(w.answers, answer)
			w.mu.Unlock()
			time.Sleep(50 * time.Millisecond)
		}
	}()
	return w
}

// stop ends the watch and returns the answers that were not one of allowed.
func (w *edgeWatch) stop(allowed ...string) []string {
	w.cancel()
	<-w.done
	var bad []string
	for _, a := range w.answers {
		ok := false
		for _, want := range allowed {
			ok = ok || a == want
		}
		if !ok {
			bad = append(bad, a)
		}
	}
	return bad
}
