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
		if _, err := m.Halt(t.Context(), a, time.Minute); err != nil {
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
		if _, err := m.Halt(t.Context(), a, 10*time.Minute); err != nil {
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
	if ran, err := m.Halt(t.Context(), paused, time.Minute); err != nil || ran {
		t.Fatal(ran, err)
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
	if _, err := m.Halt(t.Context(), wiki, time.Minute); err == nil || !strings.Contains(err.Error(), "does not stop") {
		t.Errorf("%v", err)
	}
	// Once more, and how it ran is not forgotten for it.
	r.stuck = ""
	if _, err := m.Halt(t.Context(), wiki, time.Minute); err != nil {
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
	if _, err := m.Halt(t.Context(), wiki, time.Minute); err != nil {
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
	_, err := m.Halt(t.Context(), App{Name: "wiki", Part: "app"}, time.Minute)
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
	if _, err := m.Halt(t.Context(), wiki, time.Minute); err != nil {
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
		go func() { _, err := m.Halt(t.Context(), a, time.Minute); halted <- err }()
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

// coolifyApp is the container of an app that Coolify started.
func coolifyApp(uuid, name string) docker.Container {
	return docker.Container{ID: name, Names: []string{"/" + name}, State: "running", ImageID: "sha256:" + name,
		Labels: map[string]string{"coolify.managed": "true", "coolify.name": uuid, composeProject: uuid, composeService: name}}
}

func composeApp(project, service, state string) docker.Container {
	name := project + "-" + service + "-1"
	return docker.Container{ID: name, Names: []string{"/" + name}, State: state, Labels: map[string]string{composeProject: project, composeService: service}}
}

// An app that is there under another name would go on and save what nobody
// copies any more.
func TestHaltingWhatIsNotFound(t *testing.T) {
	renamed := coolifyApp("abc123", "my-shop")
	renamed.Labels[composeService] = "web"
	renamed.Labels["coolify.name"] = ""
	preview := coolifyApp("abc123", "abc123-pr-7")
	preview.Labels["coolify.pullRequestId"] = "7"
	for name, tc := range map[string]struct {
		app   App
		there []docker.Container
		runs  string
	}{
		"nothing at all":                       {app: App{Name: "abc123"}},
		"the app under another name":           {App{Name: "abc123"}, []docker.Container{renamed}, "my-shop"},
		"only a preview of it":                 {App{Name: "abc123"}, []docker.Container{preview}, ""},
		"all services have more in their name": {App{"shop", "web"}, []docker.Container{composeApp("shop", "web-ab12", "running"), composeApp("shop", "db-ab12", "running")}, "shop-web-ab12-1"},
		"another service of the file":          {App{"shop", "web"}, []docker.Container{composeApp("shop", "web-worker", "running"), composeApp("shop", "db", "running")}, ""},
		"that one is stopped too":              {App{"shop", "web"}, []docker.Container{composeApp("shop", "web-ab12", "exited")}, ""},
	} {
		m, r := theirServer(t)
		r.list = append(r.list, tc.there...)
		ran, err := m.Halt(t.Context(), tc.app, time.Minute)
		if tc.runs != "" {
			if err == nil || !strings.Contains(err.Error(), tc.runs+" runs there and looks like it") {
				t.Errorf("%s: %v", name, err)
			}
			if images, volumes := m.Halted(); len(images)+len(volumes) != 0 || slices.ContainsFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, "stop ") }) {
				t.Errorf("%s: something was stopped: %v", name, r.calls)
			}
		} else if err != nil || ran {
			t.Errorf("%s: %v %v", name, ran, err)
		}
	}
}

// A push to an app deploys it again while it moves, and the old platform takes
// away what ran before. Made again, that would be a second one beside the new.
func TestNoSecondOneBesideANewerDeploy(t *testing.T) {
	m, r := theirServer(t)
	a := App{Name: "abc123"}
	first, second := "abc123-20270104T170412", "abc123-20270104T171500"
	r.list = append(r.list, coolifyApp("abc123", first))
	if ran, err := m.Halt(t.Context(), a, time.Minute); err != nil || !ran {
		t.Fatal(ran, err)
	}
	r.list = slices.DeleteFunc(r.list, func(c docker.Container) bool { return c.ID == first })
	r.list = append(r.list, coolifyApp("abc123", second))
	if err := m.Hold(t.Context(), a, time.Minute); err == nil {
		t.Error("nobody noticed the new one")
	}
	r.calls = nil
	if err := m.Unhalt(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 0 {
		t.Errorf("it did %v", r.calls)
	}
	// Also if it is stopped once more before it goes back.
	for range 2 {
		if _, err := m.Halt(t.Context(), a, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Unhalt(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if got := r.running(); !slices.Contains(got, second) || slices.ContainsFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, "recreate") }) {
		t.Errorf("running %v, calls %v", got, r.calls)
	}
}

func TestWhatRanBeforeAStopThatFailedHalfway(t *testing.T) {
	one, two, three := stopped{Container: "web-1", Restart: "always"}, stopped{Container: "web-2", Restart: "always"}, stopped{Container: "web-3", Restart: "always"}
	policyGone := one
	policyGone.Restart = "no"
	db := stopped{Service: "db", Replicas: 1}
	same := func(a, b []stopped) bool {
		return slices.EqualFunc(a, b, func(x, y stopped) bool {
			return x.Container == y.Container && x.Service == y.Service && x.Restart == y.Restart
		})
	}
	for name, tc := range map[string]struct{ now, was, want []stopped }{
		"one did not stop":         {[]stopped{policyGone}, []stopped{one, two}, []stopped{one, two}},
		"all stopped":              {nil, []stopped{one, db}, []stopped{one, db}},
		"deployed again meanwhile": {[]stopped{three}, []stopped{one, two, db}, []stopped{three, db}},
	} {
		if got := also(slices.Clone(tc.now), tc.was); !same(got, tc.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A swarm deletes the container of what does not run, and all that is in it.
func TestAnAppIsNotStoppedIfItsFilesWouldGo(t *testing.T) {
	anonymous := strings.Repeat("ab", 32)
	halt := func(t *testing.T, files []string, changes ...string) ([]string, error) {
		m, r := theirServer(t)
		at := m.path("/var/lib/docker/volumes/" + anonymous + "/_data")
		if err := os.MkdirAll(at, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			write(t, at+"/"+f, "x")
		}
		for i := range r.list {
			if r.list[i].Labels[swarmService] == "shop-web" {
				r.list[i].Mounts = append(r.list[i].Mounts, docker.Mounted{Type: "volume", Name: anonymous, Source: "/var/lib/docker/volumes/" + anonymous + "/_data", Destination: "/uploads"})
			}
		}
		r.changes = changes
		_, err := m.Halt(t.Context(), App{Name: "shop-web"}, time.Minute)
		return r.calls, err
	}
	for name, tc := range map[string]struct {
		files, changes []string
		want           string
	}{
		"a volume without a name": {files: []string{"cat.jpg"}, want: "shop-web keeps /uploads in its container"},
		"an SQLite database":      {changes: []string{"/app", "/app/shop.sqlite3", "/app/shop.sqlite3-wal"}, want: "shop-web keeps /app/shop.sqlite3 in its container"},
		"nothing that matters":    {changes: []string{"/tmp/x.db", "/root/.cache/pip/http.db", "/app/server.pid"}},
	} {
		calls, err := halt(t, tc.files, tc.changes...)
		scaled := slices.Contains(calls, "scale shop-web 0")
		if tc.want == "" && (err != nil || !scaled) || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || scaled) {
			t.Errorf("%s: %v, %v", name, err, calls)
		}
	}
}

// The hold of a minute ago may arrive after the last one.
func TestStoppedForGoodStaysSo(t *testing.T) {
	m, r := theirServer(t)
	now := time.Now()
	m.Now = func() time.Time { return now }
	web := App{Name: "shop-web"}
	if _, err := m.Halt(t.Context(), web, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, lease := range []time.Duration{0, 10 * time.Minute} {
		if err := m.Hold(t.Context(), web, lease); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Hour)
	m.expire(t.Context())
	if slices.Contains(r.running(), "shop-web.1.x") {
		t.Error("it runs again")
	}
}

// A container may ask for more time to stop than others.
func TestAnAppStopsAsSlowlyAsItAsksFor(t *testing.T) {
	for own, want := range map[int]time.Duration{0: 10 * time.Second, 1: 10 * time.Second, 45: 45 * time.Second, 3600: 2 * time.Minute} {
		m, r := theirServer(t)
		d := r.details["wiki-app-1"]
		if own > 0 {
			d.Config.StopTimeout = &own
		}
		r.details["wiki-app-1"] = d
		if _, err := m.Halt(t.Context(), App{Name: "wiki", Part: "app"}, time.Minute); err != nil {
			t.Fatal(err)
		}
		if r.patience != want {
			t.Errorf("%d: %v", own, r.patience)
		}
	}
}
