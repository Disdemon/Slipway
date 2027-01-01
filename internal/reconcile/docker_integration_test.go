package reconcile

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestRecoveryInRealDocker runs an app out of memory, and one that freezes:
// the first is told apart from any other crash and paused when it goes on,
// the second is restarted.
func TestRecoveryInRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var ahead atomic.Int64 // how far the watch's clock runs ahead
	watch := &Watch{Docker: client, NodeID: "test-" + id, Log: log, Now: func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }}
	hog := workload.Spec{Name: "hog-" + id, Image: "busybox:1.37", MemoryBytes: 32 << 20,
		// It fills its memory once it has run for long enough to be deployed.
		Command: []string{"sh", "-c", "sleep 7; exec tail /dev/zero"}}
	web := workload.Spec{Name: "web-" + id, Image: "busybox:1.37", MemoryBytes: 64 << 20, MemoryReserved: 16 << 20, CPUReserved: 250, Health: &workload.HealthCheck{Path: "/index.html", Port: 8080},
		// It answers for a while, then stops without exiting.
		Command: []string{"sh", "-c", "mkdir -p /w; echo ok >/w/index.html; httpd -f -p 8080 -h /w & sleep 6; kill -STOP $!; wait"}}
	var status map[string]*agentv1.WorkloadStatus
	w := &Workloads{Runtime: client, NodeID: watch.NodeID, Watch: watch, Log: log, StopTimeout: time.Second, PullTimeout: 2 * time.Minute,
		Desired: func() Desired { return Desired{Known: true, Generation: 1, Workloads: []workload.Spec{web, hog}} },
		OnStatus: func(r *agentv1.ReportStatusRequest) {
			status = map[string]*agentv1.WorkloadStatus{}
			for _, s := range r.GetWorkloads() {
				status[s.GetName()] = s
			}
		}}
	t.Cleanup(func() {
		cs, err := client.ListContainers(context.Background(), map[string]string{LabelNode: watch.NodeID})
		if err != nil {
			t.Error(err)
		}
		for _, c := range cs {
			_ = client.RemoveContainer(context.Background(), c.ID)
		}
	})
	go watch.follow(ctx)
	until := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			if err := w.Reconcile(ctx); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			watch.Check(ctx)
			ahead.Add(int64(watchTick))
			select {
			case <-ctx.Done():
				t.Fatalf("never: %s; status %v", what, status)
			case <-time.After(time.Second):
			}
		}
	}
	until("the hog runs out of memory", func() bool { return status[hog.Name].GetTrouble().GetOutOfMemory() })
	until("the frozen app is restarted", func() bool { return status[web.Name].GetTrouble().GetRestartedAt() != 0 })
	until("it answers again", func() bool {
		tr := status[web.Name].GetTrouble()
		return tr.GetUnansweredSince() == 0 && status[web.Name].GetState() == agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
	})
}

// TestAgainstRealDocker drives a real Docker daemon. It runs when
// DOKFORGE_DOCKER_TESTS=1, as CI sets; it pulls busybox from Docker Hub.
func TestAgainstRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("docker: %v", err)
	}

	// A node ID of its own keeps this test away from anything else on the host.
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	nodeID := "test-" + hex.EncodeToString(b)
	var desired Desired
	w := &Workloads{
		Runtime:     client,
		NodeID:      nodeID,
		Desired:     func() Desired { return desired },
		Log:         slog.New(slog.NewTextHandler(os.Stderr, nil)),
		StopTimeout: time.Second,
		PullTimeout: 2 * time.Minute,
	}
	list := func() []docker.Container {
		t.Helper()
		cs, err := client.ListContainers(ctx, map[string]string{LabelNode: nodeID})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	t.Cleanup(func() {
		// ctx is cancelled by now: deferred calls run before cleanups.
		bg := context.Background()
		cs, err := client.ListContainers(bg, map[string]string{LabelNode: nodeID})
		if err != nil {
			t.Errorf("cleanup: %v", err)
			return
		}
		for _, c := range cs {
			_ = client.RemoveContainer(bg, c.ID)
		}
	})

	spec := workload.Spec{
		Name:    "it-" + hex.EncodeToString(b),
		Image:   "busybox:1.37",
		Command: []string{"sleep", "300"},
		Env:     map[string]string{"VERSION": "1"},
	}
	desired = Desired{Known: true, Generation: 1, Workloads: []workload.Spec{spec}}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	cs := list()
	if len(cs) != 1 || !cs[0].Running() {
		t.Fatalf("after create: %+v", cs)
	}
	first := cs[0].ID

	// Unchanged: the same container stays.
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if cs := list(); len(cs) != 1 || cs[0].ID != first {
		t.Fatalf("an unchanged spec replaced the container: %+v", cs)
	}

	// Changed: a new container replaces the old one.
	spec.Env["VERSION"] = "2"
	desired = Desired{Known: true, Generation: 2, Workloads: []workload.Spec{spec}}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if cs := list(); len(cs) != 1 || cs[0].ID == first || !cs[0].Running() {
		t.Fatalf("after change: %+v", cs)
	}

	// Removed from the desired state: the container goes.
	desired = Desired{Known: true, Generation: 3}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if cs := list(); len(cs) != 0 {
		t.Fatalf("after removal: %+v", cs)
	}
}

// TestEntrypointUserAndSharedVolumeInDocker starts two services that use one
// volume, one of them as another user and through an entrypoint of its own.
func TestEntrypointUserAndSharedVolumeInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	nodeID, volume := "test-"+id, "test-"+id+"-files"
	web := workload.Spec{Name: "web-" + id, Image: "busybox:1.37", Command: []string{"sh", "-c", "echo hello >/www/note; exec sleep 300"},
		Volumes: []workload.Volume{{Name: volume, Path: "/www"}}}
	worker := workload.Spec{Name: "worker-" + id, Image: "busybox:1.37", Entrypoint: []string{"/bin/sh", "-c", `exec "$@"`, "start"}, Command: []string{"sleep", "299"}, User: "1000:1001",
		Volumes: []workload.Volume{{Name: volume, Path: "/files", ReadOnly: true}}}
	w := &Workloads{Runtime: client, NodeID: nodeID, StopTimeout: time.Second, PullTimeout: 2 * time.Minute, Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
		Desired: func() Desired { return Desired{Known: true, Generation: 1, Workloads: []workload.Spec{web, worker}} }}
	t.Cleanup(func() {
		ctx := context.Background()
		cs, err := client.ListContainers(ctx, map[string]string{LabelNode: nodeID})
		if err != nil {
			t.Error(err)
		}
		for _, c := range cs {
			_ = client.RemoveContainer(ctx, c.ID)
		}
		_ = client.RemoveVolume(ctx, workload.DockerVolumeName(volume))
	})
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	cs, err := client.ListContainers(ctx, map[string]string{LabelWorkload: worker.Name})
	if err != nil || len(cs) != 1 || !cs[0].Running() || !cs[0].Uses(workload.DockerVolumeName(volume)) {
		t.Fatalf("the worker: %+v, %v", cs, err)
	}
	const want = "1000:1001 hello sleep 299"
	got := ""
	for got != want {
		var out, errOut bytes.Buffer
		if _, err := client.Exec(ctx, cs[0].ID, []string{"sh", "-c", `echo "$(id -u):$(id -g) $(cat /files/note) $(tr '\0' ' ' </proc/1/cmdline)"`}, nil, &out, &errOut); err != nil {
			t.Fatalf("%v, last %q %s", err, got, errOut.String())
		}
		got = strings.TrimSpace(out.String())
		time.Sleep(300 * time.Millisecond)
	}
}

// TestRunsOnceInDocker: a job that fails once is tried again, ends well, and
// is not run again by the passes after it.
func TestRunsOnceInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	nodeID, volume := "test-"+id, "test-"+id+"-files"
	job := workload.Spec{Name: "job-" + id, Image: "busybox:1.37", Volumes: []workload.Volume{{Name: volume, Path: "/files"}},
		Command: []string{"sh", "-c", "echo run >>/files/runs; [ $(wc -l </files/runs) -ge 2 ]"}, Once: &workload.Once{Retries: 2}}
	var status *agentv1.ReportStatusRequest
	deploy := uint64(1)
	w := &Workloads{Runtime: client, NodeID: nodeID, StopTimeout: time.Second, PullTimeout: 2 * time.Minute, Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
		OnStatus: func(st *agentv1.ReportStatusRequest) { status = st },
		Desired: func() Desired {
			return Desired{Known: true, Generation: deploy, Workloads: []workload.Spec{job}, Deploys: map[string]uint64{job.Name: deploy}}
		}}
	t.Cleanup(func() {
		ctx := context.Background()
		cs, err := client.ListContainers(ctx, map[string]string{LabelNode: nodeID})
		if err != nil {
			t.Error(err)
		}
		for _, c := range cs {
			_ = client.RemoveContainer(ctx, c.ID)
		}
		_ = client.RemoveVolume(ctx, workload.DockerVolumeName(volume))
	})
	run := func(number uint64) {
		t.Helper()
		deploy = number
		for {
			if err := w.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			st := status.GetWorkloads()[0]
			if st.GetFinishedDeploy() == number {
				return
			}
			if st.GetFailedDeploy() == number || ctx.Err() != nil {
				t.Fatalf("deploy %d: %v", number, st)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	only := func() docker.ContainerDetails {
		t.Helper()
		cs, err := client.ListContainers(ctx, map[string]string{LabelWorkload: job.Name})
		if err != nil || len(cs) != 1 || cs[0].Running() {
			t.Fatalf("containers: %+v, %v", cs, err)
		}
		d, err := client.InspectContainer(ctx, cs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	run(1)
	first := only()
	if first.RestartCount != 1 {
		t.Errorf("tried again %d times, want 1", first.RestartCount)
	}
	run(1)
	if again := only(); again.ID != first.ID || again.State.StartedAt != first.State.StartedAt {
		t.Errorf("it ran again: %+v, was %+v", again, first)
	}
	run(2)
	if second := only(); second.ID == first.ID {
		t.Error("the next deploy did not run it")
	}
}
