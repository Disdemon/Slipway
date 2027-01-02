package cronjob_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/cronjob"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestCronDuringPreDeployAgainstRealDocker holds a cron run while a
// pre-deploy command runs, then runs one on the version still serving and,
// once the command has succeeded, one on the new version. The versions are
// two busybox images, told apart by what busybox says of itself. It runs
// when DOKFORGE_DOCKER_TESTS=1.
func TestCronDuringPreDeployAgainstRealDocker(t *testing.T) {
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
	nodeID, app := "test-"+suffix, "cronpd-"+suffix
	t.Cleanup(func() {
		cs, err := client.ListContainers(context.Background(), map[string]string{reconcile.LabelNode: nodeID})
		if err != nil {
			t.Errorf("cleanup: %v", err)
		}
		for _, c := range cs {
			_ = client.RemoveContainer(context.Background(), c.ID)
		}
	})

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	version := func(image string) workload.Spec {
		return workload.Spec{Name: app, Image: image, Command: []string{"sleep", "600"}}
	}
	var mu sync.Mutex
	desired := reconcile.Desired{Known: true, Generation: 1, Workloads: []workload.Spec{version("busybox:1.36")},
		Deploys: map[string]uint64{app: 1}}
	current := func() reconcile.Desired {
		mu.Lock()
		defer mu.Unlock()
		return desired
	}
	w := &reconcile.Workloads{Runtime: client, NodeID: nodeID, Desired: current, Log: log,
		StopTimeout: 2 * time.Second, PullTimeout: 2 * time.Minute, ProbeInterval: 200 * time.Millisecond}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}

	// The next version waits for its command, which is long.
	next := version("busybox:1.37")
	next.PreDeploy = &workload.PreDeploy{Command: "sleep 120"}
	mu.Lock()
	desired.Generation, desired.Workloads, desired.Deploys = 2, []workload.Spec{next}, map[string]uint64{app: 2}
	desired.PreDeployStep = map[string]agentv1.PreDeployStep{app: agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN}
	mu.Unlock()
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}

	var runs []*agentv1.CronRun
	done := map[uint64]*agentv1.CronRunStatus{}
	r := &cronjob.Runner{Docker: client, NodeID: nodeID, Log: log,
		Config: func(ctx context.Context, _ *agentv1.DesiredState, name string, serving bool) (docker.ContainerConfig, error) {
			return w.JobConfig(ctx, current(), name, serving)
		},
		Current: func() *agentv1.DesiredState {
			mu.Lock()
			defer mu.Unlock()
			return &agentv1.DesiredState{CronRuns: runs}
		},
		Changed: func() <-chan struct{} { return nil },
		OnStatus: func(sts []*agentv1.CronRunStatus) {
			mu.Lock()
			defer mu.Unlock()
			for _, st := range sts {
				done[st.GetNumber()] = st
			}
		},
	}
	run := func(number uint64, hold, serving bool) *agentv1.CronRun {
		return &agentv1.CronRun{JobId: "cron_tick", Job: "tick", Number: number, Workload: app,
			Command: []string{"/bin/sh", "-c", "busybox | head -n 1"}, TimeoutSeconds: 60, Hold: hold, Serving: serving}
	}
	give := func(c ...*agentv1.CronRun) {
		mu.Lock()
		runs = c
		mu.Unlock()
		r.Sync(ctx)
	}
	output := func(number uint64) string {
		t.Helper()
		for ctx.Err() == nil {
			mu.Lock()
			st := done[number]
			mu.Unlock()
			switch st.GetState() {
			case agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED:
				return st.GetOutput()
			case agentv1.CronRunState_CRON_RUN_STATE_FAILED, agentv1.CronRunState_CRON_RUN_STATE_TIMED_OUT:
				t.Fatalf("run %d: %v", number, st)
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("run %d never ended", number)
		return ""
	}

	// Held: no container is made for it.
	give(run(1, true, false))
	cs, err := client.ListContainers(ctx, map[string]string{reconcile.LabelNode: nodeID, reconcile.LabelCron: "true"})
	if err != nil || len(cs) != 0 {
		t.Fatalf("a held run has containers: %v %v", cs, err)
	}
	// It may wait no longer: it runs on what serves.
	give(run(1, false, true))
	if out := output(1); !strings.Contains(out, "v1.36") {
		t.Fatalf("while the command runs: %q, want the old version", out)
	}
	// The command succeeded: the next run takes the new image.
	give(run(2, false, false))
	if out := output(2); !strings.Contains(out, "v1.37") {
		t.Fatalf("after the command: %q, want the new version", out)
	}
}
