package reconcile

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// eventlessDocker is a fakeRuntime whose events the test sends itself.
type eventlessDocker struct{ *fakeRuntime }

func (eventlessDocker) ContainerEvents(ctx context.Context, _ string, _ []string, _ time.Time, _ func(docker.Event)) error {
	<-ctx.Done()
	return ctx.Err()
}

type watchHarness struct {
	*harness
	t     *testing.T
	clock time.Time
	watch *Watch
	// dead workloads do not answer once they serve.
	dead  map[string]bool
	woken int
}

func newWatchHarness(t *testing.T, specs ...workload.Spec) *watchHarness {
	h := &watchHarness{harness: newHarness(), t: t, clock: time.Now(), dead: map[string]bool{}}
	h.watch = &Watch{Docker: eventlessDocker{h.rt}, NodeID: h.w.NodeID, Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return h.clock }, Wake: func() { h.woken++ },
		Probe: func(_ context.Context, p ProbeTarget) error {
			if h.dead[p.Host] {
				return errors.New("no answer")
			}
			return nil
		}}
	h.w.Watch = h.watch
	h.desired = Desired{Known: true, Generation: 1, Workloads: specs}
	for _, s := range specs {
		h.desired.Routes = append(h.desired.Routes, &agentv1.Route{Domain: s.Name, Workload: s.Name, Port: 80})
	}
	h.pass()
	h.pass() // the watch learns what serves
	h.rt.takeCalls()
	return h
}

func (h *watchHarness) pass() *agentv1.WorkloadStatus {
	h.t.Helper()
	if err := h.w.Reconcile(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
	return h.status.Workloads[0]
}

// run lets time pass, with a check and a pass every ten seconds.
func (h *watchHarness) run(d time.Duration) {
	h.t.Helper()
	for end := h.clock.Add(d); h.clock.Before(end); {
		h.clock = h.clock.Add(watchTick)
		h.watch.Check(h.t.Context())
		h.pass()
	}
}

// event has Docker report something about a workload's container.
func (h *watchHarness) event(name, action string, attrs ...string) {
	h.t.Helper()
	h.clock = h.clock.Add(time.Second)
	e := docker.Event{Action: action, At: h.clock, Attributes: map[string]string{LabelWorkload: name}}
	for i := 0; i < len(attrs); i += 2 {
		e.Attributes[attrs[i]] = attrs[i+1]
	}
	for _, c := range h.rt.containers {
		if c.Labels[LabelWorkload] == name {
			e.ID = c.ID
		}
	}
	h.watch.handle(e)
}

func (h *watchHarness) count(prefix string) int {
	n := 0
	for _, c := range h.rt.takeCalls() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func app(name string) workload.Spec { return workload.Spec{Name: name, Image: name + ":1"} }

func TestWatchRestartsAnAppThatDoesNotAnswer(t *testing.T) {
	h := newWatchHarness(t, app("web"))
	h.run(5 * time.Minute)
	if n := h.count("stop"); n != 0 {
		t.Fatalf("an app that answers was stopped %d times", n)
	}
	h.dead["web"] = true
	h.run(40 * time.Second)
	if st := h.pass(); h.count("stop") != 0 {
		t.Fatalf("restarted too soon: %v", st)
	}
	h.run(time.Minute)
	calls := h.rt.takeCalls()
	if len(calls) != 2 || calls[0] != "stop c01" || calls[1] != "start c01" {
		t.Fatalf("calls %q", calls)
	}
	h.dead["web"] = false
	h.run(5 * time.Minute)
	st := h.pass()
	if h.count("stop") != 0 || st.State != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("after it answers again: %v", st)
	}
	if tr := st.Trouble; tr.GetRestartedAt() == 0 || tr.GetUnansweredSince() != 0 || tr.GetRestarts() != 0 {
		t.Errorf("trouble %v", tr)
	}

	// One that never answers again is left alone after a few restarts.
	h.dead["web"] = true
	h.run(time.Hour)
	if n := h.count("stop"); n != MaxHealthRestarts {
		t.Errorf("restarted %d times", n)
	}
	if tr := h.pass().Trouble; !tr.GetGaveUp() || !strings.Contains(tr.GetUnansweredError(), "GET / on port 80: no answer") {
		t.Errorf("trouble %v", tr)
	}
	h.dead["web"] = false
	h.run(time.Minute)
	if tr := h.pass().Trouble; tr.GetGaveUp() || tr.GetUnansweredSince() != 0 {
		t.Errorf("after it answers: %v", tr)
	}
}

func TestWatchLeavesAlone(t *testing.T) {
	off := app("web")
	off.Health = &workload.HealthCheck{NoRestart: true}
	h := newWatchHarness(t, off)
	h.dead["web"] = true
	h.run(10 * time.Minute)
	for range CrashLimit + 1 {
		h.event("web", "die", "exitCode", "1")
	}
	st := h.pass()
	if h.count("stop") != 0 || st.State != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || st.Trouble.GetUnansweredSince() == 0 {
		t.Errorf("an app with restarts off: %v", st)
	}

	// Held by a volume backup.
	h = newWatchHarness(t, app("web"))
	h.w.Pauses = &Pauses{}
	h.w.Pauses.Pause("web", "being backed up")
	h.dead["web"] = true
	h.run(5 * time.Minute)
	if h.count("stop") != 0 {
		t.Error("restarted an app a backup holds")
	}

	// Every app at once: not the apps' fault.
	h = newWatchHarness(t, app("a"), app("b"), app("c"))
	h.dead["a"], h.dead["b"], h.dead["c"] = true, true, true
	h.run(5 * time.Minute)
	if h.count("stop") != 0 {
		t.Error("restarted apps although none answers")
	}
	// Two of three: one after the other.
	h.dead["c"] = false
	h.run(20 * time.Second)
	if n := h.count("stop"); n != 1 {
		t.Errorf("%d restarted at once", n)
	}
	h.run(90 * time.Second)
	if n := h.count("stop"); n != 1 {
		t.Errorf("%d restarted next", n)
	}
}

func TestWatchPausesACrashLoop(t *testing.T) {
	h := newWatchHarness(t, app("web"))
	crash := func(n int) {
		for range n {
			h.event("web", "die", "exitCode", "3")
			h.event("web", "start")
		}
	}
	// Stops someone asked for, and good exits, are not crashes.
	for range CrashLimit {
		h.event("web", "kill", "signal", "15")
		h.event("web", "die", "exitCode", "143")
		h.event("web", "start")
		h.event("web", "die", "exitCode", "0")
		h.event("web", "start")
	}
	crash(CrashLimit - 1)
	if h.pass(); h.count("stop") != 0 || h.woken != 0 {
		t.Fatal("paused too soon")
	}
	crash(1)
	st := h.pass()
	if h.count("stop") != 1 || h.woken == 0 {
		t.Fatal("not paused")
	}
	if st.State != agentv1.WorkloadState_WORKLOAD_STATE_FAILED || !strings.Contains(st.Message, "keeps crashing") ||
		st.Trouble.GetExitCode() != 3 || st.Trouble.GetRetryAt() == 0 {
		t.Errorf("status %v", st)
	}
	h.run(CrashPause - 30*time.Second)
	if calls := h.rt.takeCalls(); len(calls) != 0 {
		t.Fatalf("while paused: %q", calls)
	}
	h.run(time.Minute)
	if h.count("start") != 1 {
		t.Fatal("not tried again")
	}
	crash(CrashRetries - 1)
	if h.pass(); h.count("stop") != 0 {
		t.Fatal("paused again too soon")
	}
	crash(1)
	if h.pass(); h.count("stop") != 1 {
		t.Fatal("not paused again")
	}
	// Someone starts it by hand.
	_ = h.rt.StartContainer(t.Context(), "c01")
	h.rt.takeCalls()
	if st := h.pass(); st.State != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || h.count("stop") != 0 {
		t.Errorf("started by hand: %v", st)
	}
}

func TestWatchSeesMemoryRunOut(t *testing.T) {
	h := newWatchHarness(t, app("web"))
	h.event("web", "oom")
	if tr := h.pass().Trouble; tr.GetProcessKilledAt() == 0 || tr.GetExitedAt() != 0 {
		t.Errorf("a process killed: %v", tr)
	}
	h.event("web", "die", "exitCode", "1")
	if tr := h.pass().Trouble; !tr.GetOutOfMemory() || tr.GetProcessKilledAt() != 0 {
		t.Errorf("killed, then exited: %v", tr)
	}
	h.clock = h.clock.Add(time.Minute)
	h.event("web", "die", "exitCode", "137")
	if tr := h.pass().Trouble; tr.GetOutOfMemory() || tr.GetExitCode() != 137 {
		t.Errorf("killed by something else: %v", tr)
	}
	h.event("web", "oom") // reported late
	if tr := h.pass().Trouble; !tr.GetOutOfMemory() {
		t.Errorf("reported after the exit: %v", tr)
	}
}

func TestRolloutSaysMemoryRanOut(t *testing.T) {
	h := newWatchHarness(t, app("web"))
	d := docker.ContainerDetails{ID: "c01"}
	d.State.OOMKilled = true
	if err := h.watch.explain(errors.New("exited"), d, 512<<20); err.Error() != "the container ran out of memory: its limit is 512 MiB" {
		t.Error(err)
	}
	d.State.OOMKilled = false
	h.event("web", "die", "exitCode", "2")
	if err := h.watch.explain(errors.New("restarted"), d, 0); err.Error() != "the container exited with code 2" {
		t.Error(err)
	}
	var none *Watch
	if err := none.explain(errors.New("as it was"), docker.ContainerDetails{}, 0); err.Error() != "as it was" {
		t.Error(err)
	}
}

func TestLiveCheckTakesAnyAnswer(t *testing.T) {
	status := http.StatusInternalServerError
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	for _, strict := range []bool{false, true} {
		h := newWatchHarness(t, app("web"))
		h.watch.Probe = func(ctx context.Context, p ProbeTarget) error {
			p.Address = strings.TrimPrefix(srv.URL, "http://")
			return HTTPProbe(ctx, p)
		}
		if strict {
			spec := app("web")
			spec.Health = &workload.HealthCheck{Path: "/healthz"}
			h.desired.Workloads = []workload.Spec{spec}
			h.pass()
			h.pass()
			h.rt.takeCalls()
		}
		h.run(3 * time.Minute)
		if stopped := h.count("stop") > 0; stopped != strict {
			t.Errorf("a page that answers 500, chosen %v: restarted %v", strict, stopped)
		}
	}
}

func TestNoRestartIsNotInTheHash(t *testing.T) {
	a, b := app("web"), app("web")
	b.Health = &workload.HealthCheck{NoRestart: true}
	if a.Hash() != b.Hash() || !b.LeftAlone() {
		t.Error("turning restarts off replaces the container")
	}
	if got := workload.FromProto(b.Proto()); !got.LeftAlone() {
		t.Error("not sent to the agent")
	}
	if !slices.Equal([]bool{a.LeftAlone()}, []bool{false}) {
		t.Error("on by default")
	}
}
