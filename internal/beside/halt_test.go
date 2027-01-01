package beside

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/proxy"
)

func TestHaltingAnApp(t *testing.T) {
	defer func(d time.Duration) { haltWait = d }(haltWait)
	haltWait = 50 * time.Millisecond
	m, r := theirServer(t)
	before := r.running()
	web, wiki := App{Name: "shop-web"}, App{Name: "wiki", Part: "app"}
	for _, a := range []App{web, wiki} {
		if err := m.Halt(t.Context(), a, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	// Only these two stopped, and nothing starts the container again.
	if got := r.running(); slices.Contains(got, "shop-web.1.x") || slices.Contains(got, "wiki-app-1") || len(got) != len(before)-2 {
		t.Errorf("running %v", got)
	}
	if !slices.Contains(r.calls, "restart wiki-app-1 no") || slices.ContainsFunc(r.calls, func(c string) bool { return strings.Contains(c, "shop-db 0") }) {
		t.Errorf("calls %v", r.calls)
	}
	if err := m.Hold(t.Context(), web, time.Minute); err != nil {
		t.Error(err)
	}
	// The rest of the platform stays as it is while they move.
	if err := m.TurnOff(t.Context()); err == nil || !strings.Contains(err.Error(), "moving over") {
		t.Errorf("turned off meanwhile: %v", err)
	}
	// An agent that starts anew knows of them, and how they ran.
	again, err := New("dokploy", r, m.NodeID, m.File, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	again.Root = m.Root
	// A clean-up deleted the container meanwhile.
	r.list = slices.DeleteFunc(r.list, func(c docker.Container) bool { return c.ID == "wiki-app-1" })
	for _, a := range []App{web, wiki, {Name: "never-halted"}} {
		if err := again.Unhalt(t.Context(), a); err != nil && a != wiki {
			t.Error(a, err)
		}
	}
	if !slices.Contains(r.running(), "shop-web.1.x") {
		t.Errorf("running %v", r.running())
	}
	if !slices.Contains(r.calls, `recreate {"name":"wiki-app-1"}`) {
		t.Errorf("the container was not made again: %v", r.calls)
	}
	if err := again.Hold(t.Context(), web, time.Minute); err == nil || !strings.Contains(err.Error(), "again") {
		t.Errorf("it runs, and is held: %v", err)
	}
}

func TestAHaltedAppStartsWhenNobodyAsksAnyMore(t *testing.T) {
	m, r := theirServer(t)
	now := time.Now()
	m.Now = func() time.Time { return now }
	web, wiki := App{Name: "shop-web"}, App{Name: "wiki", Part: "app"}
	for _, a := range []App{web, wiki} {
		if err := m.Halt(t.Context(), a, 10*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(9 * time.Minute)
	m.expire(t.Context())
	if slices.Contains(r.running(), "shop-web.1.x") {
		t.Error("it started before its time")
	}
	// One moved for good.
	if err := m.Hold(t.Context(), wiki, 0); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	m.expire(t.Context())
	if got := r.running(); !slices.Contains(got, "shop-web.1.x") || slices.Contains(got, "wiki-app-1") {
		t.Errorf("running %v", got)
	}
	// dokd comes back and would go on with the move.
	if err := m.Hold(t.Context(), web, time.Minute); err == nil {
		t.Error("the move goes on although the old app runs")
	}
}

func TestHaltingWhatItsOwnerStopped(t *testing.T) {
	m, r := theirServer(t)
	paused := App{Name: "shop-paused"}
	if err := m.Halt(t.Context(), paused, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := m.Unhalt(t.Context(), paused); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, "scale shop-paused") }) {
		t.Errorf("calls %v", r.calls)
	}
}

func TestHaltingWhatDoesNotStop(t *testing.T) {
	m, r := theirServer(t)
	r.stuck = "wiki-app-1"
	wiki := App{Name: "wiki", Part: "app"}
	if err := m.Halt(t.Context(), wiki, time.Minute); err == nil || !strings.Contains(err.Error(), "does not stop") {
		t.Errorf("%v", err)
	}
	// Once more, and how it ran is not forgotten for it.
	r.stuck = ""
	if err := m.Halt(t.Context(), wiki, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := m.Unhalt(t.Context(), wiki); err != nil {
		t.Fatal(err)
	}
	if got := r.calls[len(r.calls)-2:]; !slices.Equal(got, []string{"restart wiki-app-1 unless-stopped", "start wiki-app-1"}) {
		t.Errorf("calls %v", got)
	}
}

func TestWhatAVisitorSees(t *testing.T) {
	m := newManager(t, &fakeDocker{})
	m.Probe = func(_ context.Context, host, path string) (Answer, error) {
		switch {
		case host == "down.example.com":
			return Answer{}, errors.New("nobody answers")
		case path == proxy.BesideCheck && host != "there.example.com":
			return Answer{Status: 200, Body: m.token}, nil
		case path == proxy.BesideCheck:
			return Answer{Status: 404, Body: "not found"}, nil
		}
		return Answer{Status: http.StatusFound}, nil
	}
	got := m.Ask(t.Context(), []string{"shop.example.com", "there.example.com", "down.example.com", "*.example.com"})
	if want := []Seen{{"shop.example.com", true, 302}, {"there.example.com", false, 302}, {"down.example.com", false, 0}, {"*.example.com", true, 302}}; !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestWhatAHaltedAppNeedsIsKept(t *testing.T) {
	m, r := theirServer(t)
	for i := range r.list {
		if r.list[i].ID == "wiki-app-1" {
			r.list[i].ImageID = "sha256:wiki"
		}
	}
	d := &keeperDocker{volumes: []docker.Volume{{Name: "wiki_data"}}}
	k := &Keeper{Docker: d, Needed: func() bool { return true }, Theirs: m.Halted, Program: os.Args[0], Log: slog.New(slog.DiscardHandler)}
	holds := func(when string, want ...string) {
		t.Helper()
		if got := d.held(); !slices.Equal(got, want) {
			t.Errorf("%s: held %v, want %v", when, got, want)
		}
	}
	pass := func(when string, want ...string) {
		t.Helper()
		if err := k.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		holds(when, want...)
	}
	need := []string{"image:sha256:wiki", "wiki_data"}
	m.Secure = func(ctx context.Context) error {
		if slices.ContainsFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, "stop ") }) {
			t.Error("it stopped before its data was safe")
		}
		if err := k.Secure(ctx); err != nil {
			return err
		}
		pass("while it still runs", need...)
		return nil
	}
	wiki := App{Name: "wiki", Part: "app"}
	if err := m.Halt(t.Context(), wiki, time.Minute); err != nil {
		t.Fatal(err)
	}
	holds("as soon as it stopped", need...)
	pass("later", need...)
	if err := m.Unhalt(t.Context(), wiki); err != nil {
		t.Fatal(err)
	}
	pass("once it runs again")
}

func TestAnAppWhoseDataIsNotSafeKeepsRunning(t *testing.T) {
	m, r := theirServer(t)
	m.Secure = func(context.Context) error { return errors.New("no disk space") }
	r.calls = nil
	err := m.Halt(t.Context(), App{Name: "wiki", Part: "app"}, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "so it was not stopped: no disk space") {
		t.Errorf("err = %v", err)
	}
	if slices.ContainsFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, "stop ") || strings.HasPrefix(c, "scale ") }) {
		t.Errorf("it was stopped: %v", r.calls)
	}
}

// An app that starts without its data looks as if it had lost everything, and
// may write a new beginning over what its owner could still bring back.
func TestAnAppWhoseDataWasDeletedDoesNotStartEmpty(t *testing.T) {
	m, r := theirServer(t)
	wiki := App{Name: "wiki", Part: "app"}
	if err := m.Halt(t.Context(), wiki, time.Minute); err != nil {
		t.Fatal(err)
	}
	r.gone, r.calls = []string{"wiki_data"}, nil
	if err := m.Unhalt(t.Context(), wiki); err == nil || !strings.Contains(err.Error(), "its volume wiki_data was deleted there") {
		t.Errorf("err = %v", err)
	}
	if len(r.calls) != 0 {
		t.Errorf("it did %v", r.calls)
	}
	// Its owner put it back.
	r.gone = nil
	if err := m.Unhalt(t.Context(), wiki); err != nil {
		t.Fatal(err)
	}
}

// Whoever presses "Go back" right away asks for a start while the app stops.
func TestAStartWaitsForTheStop(t *testing.T) {
	for _, a := range []App{{Name: "wiki", Part: "app"}, {Name: "shop-web"}} {
		m, r := theirServer(t)
		runs := func() bool {
			on, err := m.runs(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			return on
		}
		if !runs() {
			t.Fatalf("%s does not run to begin with", a)
		}
		stops, goOn := make(chan struct{}), make(chan struct{})
		m.Secure = func(context.Context) error { close(stops); <-goOn; return nil }
		halted, started := make(chan error, 1), make(chan error, 1)
		go func() { halted <- m.Halt(t.Context(), a, time.Minute) }()
		<-stops
		go func() { started <- m.Unhalt(t.Context(), a) }()
		select {
		case err := <-started:
			t.Errorf("%s: a start did not wait for the stop: %v", a, err)
			started <- err
		case <-time.After(50 * time.Millisecond):
		}
		close(goOn)
		if err := <-halted; err != nil {
			t.Fatal(err)
		}
		if err := <-started; err != nil {
			t.Fatal(err)
		}
		if !runs() {
			t.Errorf("%s stays stopped: %v", a, r.calls)
		}
		if images, volumes := m.Halted(); len(images)+len(volumes) != 0 {
			t.Errorf("%s: it still counts as stopped", a)
		}
	}
}
