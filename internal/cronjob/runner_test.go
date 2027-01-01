package cronjob

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/cron"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/reconcile"
)

// fakeDocker runs no containers: a container "exits" when the test says.
type fakeDocker struct {
	mu      sync.Mutex
	n       int
	byID    map[string]*fakeContainer
	created []string
	stopped []string
	removed []string
	// output is what the commands write; two lines if empty.
	output string
}

type fakeContainer struct {
	docker.Container
	cfg  docker.ContainerConfig
	exit chan int
}

func newFakeDocker() *fakeDocker { return &fakeDocker{byID: map[string]*fakeContainer{}} }

func (d *fakeDocker) ListContainers(_ context.Context, labels map[string]string) ([]docker.Container, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []docker.Container
	for _, c := range d.byID {
		ok := true
		for k, v := range labels {
			ok = ok && c.Labels[k] == v
		}
		if ok {
			out = append(out, c.Container)
		}
	}
	return out, nil
}

func (d *fakeDocker) add(name string, labels map[string]string) *fakeContainer {
	d.n++
	id := fmt.Sprintf("c%d", d.n)
	c := &fakeContainer{Container: docker.Container{ID: id, Names: []string{"/" + name}, Labels: labels, Created: time.Now().Unix()},
		exit: make(chan int, 1)}
	d.byID[id] = c
	return c
}

func (d *fakeDocker) CreateContainer(_ context.Context, name string, cfg docker.ContainerConfig) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.add(name, cfg.Labels)
	c.cfg = cfg
	d.created = append(d.created, name)
	return c.ID, nil
}

func (d *fakeDocker) StartContainer(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.byID[id]
	if c == nil {
		// A run that was called off may be cleaned up before it starts.
		return errors.New("no such container")
	}
	if slices.Contains(c.cfg.Cmd, "missing") {
		return errors.New(`exec: "missing": executable file not found in $PATH`)
	}
	return nil
}

func (d *fakeDocker) container(id string) *fakeContainer {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.byID[id]
}

func (d *fakeDocker) WaitContainer(ctx context.Context, id string) (int, error) {
	c := d.container(id)
	if c == nil {
		return 0, errors.New("no such container")
	}
	select {
	case code := <-c.exit:
		c.exit <- code
		return code, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (d *fakeDocker) StopContainer(_ context.Context, id string, _ time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped = append(d.stopped, id)
	return nil
}

func (d *fakeDocker) RemoveContainer(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.byID, id)
	d.removed = append(d.removed, id)
	return nil
}

func (d *fakeDocker) Logs(context.Context, string, docker.LogOptions) (string, error) {
	if d.output != "" {
		return d.output, nil
	}
	return "2026-12-12T10:00:00.123456789Z hello\n2026-12-12T10:00:01.5Z world\n", nil
}

// exit makes the container named name exit with code. A run says that it runs
// just before its container is made, so it waits for that.
func (d *fakeDocker) exit(t *testing.T, name string, code int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		d.mu.Lock()
		for _, c := range d.byID {
			if slices.Contains(c.Names, "/"+name) {
				d.mu.Unlock()
				c.exit <- code
				return
			}
		}
		d.mu.Unlock()
	}
	t.Fatalf("no container %s", name)
}

type harness struct {
	// configured are the desired states containers were configured from.
	configured []*agentv1.DesiredState
	d          *fakeDocker
	r          *Runner
	mu         sync.Mutex
	ds         *agentv1.DesiredState
	status     map[string]*agentv1.CronRunStatus
}

func newHarness(t *testing.T) *harness {
	h := &harness{d: newFakeDocker(), ds: &agentv1.DesiredState{}, status: map[string]*agentv1.CronRunStatus{}}
	h.r = &Runner{
		Docker: h.d,
		NodeID: "n1",
		Config: func(_ context.Context, ds *agentv1.DesiredState, w string, serving bool) (docker.ContainerConfig, error) {
			h.mu.Lock()
			h.configured = append(h.configured, ds)
			h.mu.Unlock()
			if w != "shop-web" {
				return docker.ContainerConfig{}, errors.New(w + " is not deployed on this server")
			}
			image := "web:1"
			if serving {
				image = "web:0"
			}
			return docker.ContainerConfig{Image: image, Env: []string{"A=1"}, Labels: map[string]string{reconcile.LabelNode: "n1"}}, nil
		},
		Current: func() *agentv1.DesiredState {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.ds
		},
		Changed:    func() <-chan struct{} { return make(chan struct{}) },
		OnStatus:   h.onStatus,
		Log:        slog.New(slog.DiscardHandler),
		MaxRunning: 1,
	}
	return h
}

func (h *harness) onStatus(s []*agentv1.CronRunStatus) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, st := range s {
		h.status[key(st.GetJobId(), st.GetNumber())] = st
	}
}

func (h *harness) set(runs ...*agentv1.CronRun) {
	h.mu.Lock()
	h.ds = &agentv1.DesiredState{CronRuns: runs}
	h.mu.Unlock()
}

// A workload that moves away is quiet once a pass saw that it has no runs, and
// the run that was going has let go of its container.
func TestQuiet(t *testing.T) {
	h := newHarness(t)
	h.set(&agentv1.CronRun{JobId: "j", Number: 1, Job: "tick", Workload: "shop-web", Command: []string{"tick"}, TimeoutSeconds: 60})
	h.r.Sync(context.Background())
	h.wait(t, "j#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	if h.r.Quiet(h.ds, "shop-web") {
		t.Fatal("quiet while a run is going")
	}
	h.set()
	if h.r.Quiet(h.ds, "shop-web") {
		t.Fatal("quiet before the change was seen")
	}
	h.r.Sync(context.Background())
	for deadline := time.Now().Add(5 * time.Second); !h.r.Quiet(h.ds, "shop-web"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never quiet")
		}
	}
	if left, _ := h.d.ListContainers(context.Background(), nil); len(left) != 0 {
		t.Fatalf("quiet with containers left: %v", left)
	}
}

// wait waits until the run's status is in state.
func (h *harness) wait(t *testing.T, k string, state agentv1.CronRunState) *agentv1.CronRunStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		st := h.status[k]
		h.mu.Unlock()
		if st.GetState() == state {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run %s never got to %s; status %v", k, state, h.status[k])
	return nil
}

func cronRun(job string, number uint64, cmd ...string) *agentv1.CronRun {
	return &agentv1.CronRun{JobId: "cron_" + job, Job: job, Number: number, Workload: "shop-web", Command: cmd, TimeoutSeconds: 60}
}

func TestRunSucceedsAndFails(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	h.set(cronRun("a", 1, "./report", "--since=1d"), cronRun("b", 1, "false"))
	h.r.Sync(ctx)
	h.wait(t, "cron_a#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)

	// One at a time: b waits for a.
	h.d.mu.Lock()
	created := slices.Clone(h.d.created)
	var cfg docker.ContainerConfig
	for _, c := range h.d.byID {
		cfg = c.cfg
	}
	h.d.mu.Unlock()
	if !slices.Equal(created, []string{"shop-web-cron-a-1"}) {
		t.Fatalf("created %v", created)
	}
	if !slices.Equal(cfg.Cmd, []string{"./report", "--since=1d"}) || cfg.Image != "web:1" || cfg.Labels[reconcile.LabelCron] != "true" ||
		cfg.Labels[reconcile.LabelCronRun] != "cron_a#1" || cfg.Labels[reconcile.LabelNode] != "n1" {
		t.Fatalf("config %+v", cfg)
	}
	h.d.exit(t, "shop-web-cron-a-1", 0)
	st := h.wait(t, "cron_a#1", agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
	if st.GetOutput() != "hello\nworld\n" || st.GetStartedAt() == nil {
		t.Fatalf("succeeded: %v", st)
	}

	h.r.Sync(ctx)
	h.wait(t, "cron_b#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	h.d.exit(t, "shop-web-cron-b-1", 3)
	st = h.wait(t, "cron_b#1", agentv1.CronRunState_CRON_RUN_STATE_FAILED)
	if st.GetExitCode() != 3 || st.GetMessage() != "" {
		t.Fatalf("failed: %v", st)
	}
	h.d.mu.Lock()
	left := len(h.d.byID)
	h.d.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d containers left", left)
	}
}

func TestRunTakesItsCommandAsTheImageDoes(t *testing.T) {
	h := newHarness(t)
	h.r.Command = func(_ context.Context, cfg docker.ContainerConfig, command []string) ([]string, error) {
		return []string{cfg.Image + " " + strings.Join(command, " ")}, nil
	}
	h.set(cronRun("a", 1, "python", "cleanup.py"))
	h.r.Sync(t.Context())
	h.wait(t, "cron_a#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	for _, c := range h.d.byID {
		if !slices.Equal(c.cfg.Cmd, []string{"web:1 python cleanup.py"}) {
			t.Fatalf("command %q", c.cfg.Cmd)
		}
	}
}

func TestRunCannotStart(t *testing.T) {
	h := newHarness(t)
	h.r.MaxRunning = 2
	h.set(cronRun("a", 1, "missing"), &agentv1.CronRun{JobId: "cron_b", Job: "b", Number: 1, Workload: "shop-gone", Command: []string{"x"}, TimeoutSeconds: 60})
	h.r.Sync(t.Context())
	st := h.wait(t, "cron_a#1", agentv1.CronRunState_CRON_RUN_STATE_FAILED)
	if st.GetExitCode() != 0 || st.GetMessage() != `could not start the command: exec: "missing": executable file not found in $PATH` {
		t.Fatalf("missing command: %v", st)
	}
	st = h.wait(t, "cron_b#1", agentv1.CronRunState_CRON_RUN_STATE_FAILED)
	if st.GetMessage() != "shop-gone is not deployed on this server" {
		t.Fatalf("missing workload: %v", st)
	}
}

func TestRunTimesOut(t *testing.T) {
	h := newHarness(t)
	r := cronRun("slow", 1, "sleep", "99")
	r.TimeoutSeconds = 1
	h.set(r)
	h.r.Sync(t.Context())
	st := h.wait(t, "cron_slow#1", agentv1.CronRunState_CRON_RUN_STATE_TIMED_OUT)
	h.d.mu.Lock()
	stopped := len(h.d.stopped)
	h.d.mu.Unlock()
	if st.GetMessage() != "stopped after 1s" || stopped != 1 {
		t.Fatalf("timed out: %v, %d stopped", st, stopped)
	}
}

func TestRunWaitsAndIsCancelled(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	later := cronRun("later", 1, "x")
	later.NotBefore = timestamppb.New(time.Now().Add(time.Hour))
	h.set(later, cronRun("a", 1, "x"))
	h.r.Sync(ctx)
	h.wait(t, "cron_a#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	h.mu.Lock()
	_, started := h.status["cron_later#1"]
	h.mu.Unlock()
	if started {
		t.Fatal("a retry started before its time")
	}

	// Gone from the desired state: stopped and removed, with no word.
	h.set(later)
	h.r.Sync(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.d.mu.Lock()
		n := len(h.d.byID)
		h.d.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the cancelled run's container stayed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.r.mu.Lock()
	_, kept := h.r.runs["cron_a#1"]
	h.r.mu.Unlock()
	if kept {
		t.Fatal("the cancelled run is still known")
	}
}

func TestRunPickedUpAgainAndStrays(t *testing.T) {
	h := newHarness(t)
	h.d.mu.Lock()
	running := h.d.add("shop-web-cron-a-1", map[string]string{reconcile.LabelCron: "true", reconcile.LabelCronRun: "cron_a#1", reconcile.LabelNode: "n1"})
	stray := h.d.add("shop-web-cron-old-9", map[string]string{reconcile.LabelCron: "true", reconcile.LabelCronRun: "cron_old#9", reconcile.LabelNode: "n1"})
	h.d.mu.Unlock()
	h.set(cronRun("a", 1, "x"))
	h.r.Sync(t.Context())
	h.wait(t, "cron_a#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	running.exit <- 0
	h.wait(t, "cron_a#1", agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	if len(h.d.created) != 0 || !slices.Contains(h.d.removed, stray.ID) || !slices.Contains(h.d.removed, running.ID) {
		t.Fatalf("created %v, removed %v", h.d.created, h.d.removed)
	}
}

// image is the image of the container named name.
func (h *harness) image(t *testing.T, name string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.d.mu.Lock()
		for _, c := range h.d.byID {
			if slices.Contains(c.Names, "/"+name) {
				h.d.mu.Unlock()
				return c.cfg.Image
			}
		}
		h.d.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no container %s", name)
	return ""
}

// TestRunConfiguredFromItsState: a run's container is configured from the
// state that let it start, not from whatever is newest when it is made.
func TestRunConfiguredFromItsState(t *testing.T) {
	h := newHarness(t)
	h.set(cronRun("tick", 1, "tick"))
	h.mu.Lock()
	let := h.ds
	h.mu.Unlock()
	h.r.Sync(t.Context())
	// A newer state that holds it arrives.
	held := cronRun("tick", 1, "tick")
	held.Hold = true
	h.set(held)
	h.image(t, "shop-web-cron-tick-1")
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.configured) != 1 || h.configured[0] != let {
		t.Fatalf("configured from %v", h.configured)
	}
}

// TestRunHeld: a run waiting for a pre-deploy command does not start, nor
// take a place among those running; let go, it starts as it is then told to.
func TestRunHeld(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	held := cronRun("tick", 1, "tick")
	held.Hold = true
	other := cronRun("other", 1, "other")
	h.set(held, other)
	h.r.Sync(ctx)
	h.wait(t, "cron_other#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	h.d.exit(t, "shop-web-cron-other-1", 0)
	h.wait(t, "cron_other#1", agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
	h.r.Sync(ctx)
	h.mu.Lock()
	_, started := h.status["cron_tick#1"]
	h.mu.Unlock()
	if started {
		t.Fatal("a held run started")
	}

	freed := cronRun("tick", 1, "tick")
	freed.Serving = true
	h.set(freed)
	h.r.Sync(ctx)
	h.wait(t, "cron_tick#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	// Told to wait again, a run that has started goes on.
	h.set(held)
	h.r.Sync(ctx)
	if image := h.image(t, "shop-web-cron-tick-1"); image != "web:0" {
		t.Fatalf("image %s, want the serving one", image)
	}
	h.d.exit(t, "shop-web-cron-tick-1", 0)
	h.wait(t, "cron_tick#1", agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
}

// TestRunHeldPickedUpAgain: an agent that restarts goes on with a run it had
// started, even if the state it is given still says it waits.
func TestRunHeldPickedUpAgain(t *testing.T) {
	h := newHarness(t)
	h.d.add("shop-web-cron-tick-1", map[string]string{reconcile.LabelNode: "n1", reconcile.LabelCron: "true", reconcile.LabelCronRun: "cron_tick#1"})
	held := cronRun("tick", 1, "tick")
	held.Hold = true
	h.set(held)
	h.r.Sync(t.Context())
	h.wait(t, "cron_tick#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
}

func TestStripTimes(t *testing.T) {
	in := "2026-12-12T10:00:00.5Z one\nnot a time two\n2026-12-12T10:00:01Z \n"
	if got := stripTimes(in); got != "one\nnot a time two\n\n" {
		t.Fatalf("%q", got)
	}
}

// restarted is a new agent on the same server.
func (h *harness) restarted(t *testing.T) *harness {
	next := newHarness(t)
	next.d = h.d
	next.r.Docker = h.d
	next.r.ResultsFile = h.r.ResultsFile
	next.ds = h.ds
	return next
}

func TestFinishedRunIsNotRunAgainAfterARestart(t *testing.T) {
	h := newHarness(t)
	h.r.ResultsFile = filepath.Join(t.TempDir(), "results.pb")
	ctx, stop := context.WithCancel(context.Background())
	h.set(cronRun("bill", 1, "charge"))
	h.r.Sync(ctx)
	h.d.exit(t, "shop-web-cron-bill-1", 3)
	first := h.wait(t, "cron_bill#1", agentv1.CronRunState_CRON_RUN_STATE_FAILED)
	stop()

	// slipd has not heard of it, and still lists the run.
	next := h.restarted(t)
	next.r.Sync(context.Background())
	got := next.wait(t, "cron_bill#1", agentv1.CronRunState_CRON_RUN_STATE_FAILED)
	if !proto.Equal(got, first) || got.GetExitCode() != 3 || got.GetOutput() == "" {
		t.Fatalf("status = %v, want %v", got, first)
	}
	if len(h.d.created) != 1 {
		t.Fatalf("the command ran again: %v", h.d.created)
	}

	// Once slipd has it, the result goes, and the next run is its own.
	next.set(cronRun("bill", 2, "charge"))
	next.r.Sync(context.Background())
	next.wait(t, "cron_bill#2", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	if raw, err := os.ReadFile(h.r.ResultsFile); err != nil || len(raw) != 0 {
		t.Fatalf("%d bytes of results kept, %v", len(raw), err)
	}
	next.d.exit(t, "shop-web-cron-bill-2", 0)
	next.wait(t, "cron_bill#2", agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
}

func TestOutputIsTextAndBounded(t *testing.T) {
	h := newHarness(t)
	h.d.output = strings.Repeat("caf\xe9 au lait\n", 40_000)
	h.set(cronRun("menu", 1, "print"))
	h.r.Sync(context.Background())
	h.d.exit(t, "shop-web-cron-menu-1", 0)
	st := h.wait(t, "cron_menu#1", agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
	if _, err := proto.Marshal(st); err != nil {
		t.Fatalf("the report cannot be sent: %v", err)
	}
	if n := len(st.GetOutput()); n > cron.MaxOutput || n < cron.MaxOutput/2 || !strings.HasSuffix(st.GetOutput(), "caf\uFFFD au lait\n") {
		t.Fatalf("%d bytes of output", n)
	}
}

// slipd's clock decides when a run starts and what its start is, not this
// server's, which is 20 minutes behind.
func TestRunGoesBySlipdsClock(t *testing.T) {
	h := newHarness(t)
	h.r.MaxRunning = 4
	slipd := time.Now().Add(20 * time.Minute)
	h.r.Now = func() time.Time { return slipd }
	due, later := cronRun("due", 1, "x"), cronRun("later", 1, "x")
	due.NotBefore = timestamppb.New(slipd.Add(-time.Second))
	later.NotBefore = timestamppb.New(slipd.Add(time.Minute))
	// One the last agent started ten minutes ago, with 50 to go.
	going := cronRun("going", 1, "x")
	going.TimeoutSeconds = 3600
	h.d.add("shop-web-cron-going-1", map[string]string{reconcile.LabelCron: "true", reconcile.LabelCronRun: "cron_going#1", reconcile.LabelNode: "n1"}).
		Created = time.Now().Add(-10 * time.Minute).Unix()
	h.set(due, later, going)
	h.r.Sync(context.Background())
	if st := h.wait(t, "cron_due#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING); !st.GetStartedAt().AsTime().Equal(slipd) {
		t.Fatalf("started at %s, want %s", st.GetStartedAt().AsTime(), slipd)
	}
	st := h.wait(t, "cron_going#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	if d := slipd.Sub(st.GetStartedAt().AsTime()); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("started %s ago", d)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.status["cron_later#1"] != nil {
		t.Fatal("a run started before its time")
	}
}

// A run whose time ran out while the agent was away, but which ended in time,
// did not time out. One whose container never started did not run.
func TestRunPickedUpAfterItsTime(t *testing.T) {
	h := newHarness(t)
	h.r.MaxRunning = 4
	labels := func(k string) map[string]string {
		return map[string]string{reconcile.LabelCron: "true", reconcile.LabelCronRun: k, reconcile.LabelNode: "n1"}
	}
	ended := h.d.add("shop-web-cron-ended-1", labels("cron_ended#1"))
	ended.Created = time.Now().Add(-3 * time.Hour).Unix()
	ended.exit <- 0
	h.d.add("shop-web-cron-made-1", labels("cron_made#1")).State = "created"
	h.set(cronRun("ended", 1, "x"), cronRun("made", 1, "x"))
	h.r.Sync(context.Background())
	h.wait(t, "cron_ended#1", agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
	h.wait(t, "cron_made#1", agentv1.CronRunState_CRON_RUN_STATE_RUNNING)
	h.d.exit(t, "shop-web-cron-made-1", 0)
	h.wait(t, "cron_made#1", agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED)
	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	if !slices.Equal(h.d.created, []string{"shop-web-cron-made-1"}) {
		t.Fatalf("created %v", h.d.created)
	}
}
