package reconcile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestPreDeployAgainstRealDocker runs pre-deploy commands before rollouts
// behind a real Caddy: the old version serves while one runs, a failed or
// overdue one leaves it serving, and one can write to the service's volume.
// It runs when DOKFORGE_DOCKER_TESTS=1.
func TestPreDeployAgainstRealDocker(t *testing.T) {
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
	volume := "predeploy-" + suffix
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
		_ = client.RemoveVolume(bg, workload.DockerVolumeName(volume))
		if err := client.RemoveNetwork(bg, network); err != nil {
			t.Errorf("cleanup network: %v", err)
		}
	})

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	httpsPort := freePort(t)
	app := "pd-" + suffix
	domain := app + ".localhost"
	page := func(body string) workload.Spec {
		return workload.Spec{Name: app, Image: "busybox:1.37", Command: []string{"sh", "-c",
			"mkdir -p /www && echo " + body + " > /www/index.html && exec httpd -f -p 8080 -h /www"}}
	}
	desired := Desired{Known: true, Routes: []*agentv1.Route{{Domain: domain, Workload: app, Port: 8080}}}
	var deploys uint64
	deploy := func(spec workload.Spec) {
		deploys++
		desired.Generation = deploys
		desired.Workloads = []workload.Spec{spec}
		desired.Deploys = map[string]uint64{app: deploys}
		desired.PreDeployStep = map[string]agentv1.PreDeployStep{}
		if spec.PreDeploy != nil {
			desired.PreDeployStep[app] = agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN
		}
	}
	var status *agentv1.WorkloadStatus
	wake := make(chan struct{}, 16)
	w := &Workloads{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Network: network, Log: log, StopTimeout: 2 * time.Second, PullTimeout: 2 * time.Minute,
		ProbeInterval: 200 * time.Millisecond,
		OnStatus:      func(r *agentv1.ReportStatusRequest) { status = r.GetWorkloads()[0] },
		Wake: func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		},
	}
	p := &Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Dir: dir, Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: freePort(t), HTTPSPort: httpsPort, Serving: w.Serving,
		Log: log, PullTimeout: 2 * time.Minute,
	}
	w.OnSwitch = p.Switch
	pass := func() {
		t.Helper()
		if err := errors.Join(w.Reconcile(ctx), p.Reconcile(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	// finish makes passes, as the agent does when the command ends, until it
	// has.
	finish := func() *agentv1.PreDeployStatus {
		t.Helper()
		for {
			pass()
			pre := status.GetPreDeploy()
			if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_RUNNING {
				return pre
			}
			select {
			case <-wake:
			case <-ctx.Done():
				t.Fatal("the command never ended")
			case <-time.After(20 * time.Second):
				t.Fatal("no wake when the command ended")
			}
		}
	}

	deploy(page("v1"))
	pass()
	expectBody(ctx, t, httpsPort, domain, "v1")

	// The old version serves while the command runs, then the new one takes
	// over without a failed request.
	next := page("v2")
	next.PreDeploy = &workload.PreDeploy{Command: "echo migrating && sleep 3"}
	watch := watchEdge(ctx, httpsPort, domain)
	deploy(next)
	pass()
	if pre := status.GetPreDeploy(); pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_RUNNING ||
		status.GetSpecHash() != page("v1").Hash() {
		t.Fatalf("status while running = %v", status)
	}
	expectBody(ctx, t, httpsPort, domain, "v1")
	pre := finish()
	if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED || !strings.Contains(pre.GetOutput(), "migrating") {
		t.Fatalf("pre = %v", pre)
	}
	expectBody(ctx, t, httpsPort, domain, "v2")
	if bad := watch.stop("v1", "v2"); len(bad) > 0 {
		t.Fatalf("during the v2 deploy the edge answered %q", bad)
	}

	// A command that fails, or runs too long, keeps the old version.
	for _, tc := range []struct {
		pre  workload.PreDeploy
		want string
	}{
		{workload.PreDeploy{Command: "echo broken; exit 3"}, "exited with code 3"},
		{workload.PreDeploy{Command: "sleep 60", TimeoutSeconds: 3}, "timed out after 3s"},
	} {
		bad := page("v3")
		bad.PreDeploy = &tc.pre
		watch = watchEdge(ctx, httpsPort, domain)
		deploy(bad)
		pre = finish()
		if pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED || pre.GetMessage() != tc.want {
			t.Fatalf("%q: pre = %v", tc.pre.Command, pre)
		}
		if got := watch.stop("v2"); len(got) > 0 {
			t.Fatalf("during the failed deploy the edge answered %q", got)
		}
		if status.GetSpecHash() != next.Hash() {
			t.Fatalf("status = %v", status)
		}
	}

	// It mounts the service's volumes, so it can migrate what is on them.
	onVolume := workload.Spec{Name: app, Image: "busybox:1.37",
		Command:   []string{"httpd", "-f", "-p", "8080", "-h", "/data"},
		Volumes:   []workload.Volume{{Name: volume, Path: "/data"}},
		PreDeploy: &workload.PreDeploy{Command: "echo from-volume > /data/index.html"}}
	deploy(onVolume)
	if pre = finish(); pre.GetState() != agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED {
		t.Fatalf("pre = %v", pre)
	}
	expectBody(ctx, t, httpsPort, domain, "from-volume")

	// Once dokd has heard, the command's container goes.
	desired.PreDeployStep = nil
	pass()
	left, err := client.ListContainers(ctx, map[string]string{LabelNode: nodeID, LabelPreDeploy: "true"})
	if err != nil || len(left) != 0 {
		t.Fatalf("pre-deploy containers left: %v %v", left, err)
	}
}
