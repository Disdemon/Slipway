package logship

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/tracing"
	"github.com/Disdemon/DokForge/internal/traffic"
)

type fakeLine struct {
	at   time.Time
	text string
}

// fakeRuntime is Docker with containers that hold the lines given to it.
type fakeRuntime struct {
	mu         sync.Mutex
	containers []docker.Container
	lines      map[string][]fakeLine
	opts       map[string][]docker.FollowOptions
}

func newRuntime() *fakeRuntime {
	return &fakeRuntime{lines: map[string][]fakeLine{}, opts: map[string][]docker.FollowOptions{}}
}

func (f *fakeRuntime) add(id, workload, state string, created time.Time) docker.Container {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := docker.Container{ID: id, State: state, Created: created.Unix(), Labels: map[string]string{"w": workload}}
	f.containers = append(f.containers, c)
	return c
}

func (f *fakeRuntime) write(id string, texts ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range texts {
		f.lines[id] = append(f.lines[id], fakeLine{time.Now(), t})
		time.Sleep(time.Millisecond)
	}
}

func (f *fakeRuntime) ListContainers(context.Context, map[string]string) ([]docker.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.containers), nil
}

func (f *fakeRuntime) Follow(ctx context.Context, id string, opts docker.FollowOptions, fn func(bool, time.Time, string)) error {
	f.mu.Lock()
	f.opts[id] = append(f.opts[id], opts)
	f.mu.Unlock()
	sent := 0
	for {
		f.mu.Lock()
		rest := slices.Clone(f.lines[id][sent:])
		sent += len(rest)
		f.mu.Unlock()
		for _, l := range rest {
			if !l.at.Before(opts.Since) {
				fn(false, l.at, l.text)
			}
		}
		if !opts.Follow {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

var sourcesOfWeb = &agentv1.LogSettings{Sources: []*agentv1.LogSource{{Workload: "web", ServiceId: "svc_web"}}}

func newShipper(t *testing.T, rt Runtime, dir string) *Shipper {
	t.Helper()
	store, err := logstore.Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	s := &Shipper{Docker: rt, Store: store, WorkloadLabel: "w", Dir: dir,
		Settings: func() *agentv1.LogSettings { return sourcesOfWeb }}
	s.init()
	s.learn(sourcesOfWeb)
	t.Cleanup(s.access.close)
	return s
}

func stored(t *testing.T, s *Shipper) []string {
	t.Helper()
	r, err := s.Store.Search(context.Background(), logstore.Query{Owner: "svc_web", Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range r.Entries {
		out = append(out, e.Line)
	}
	return out
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestLinesOutliveTheirContainer(t *testing.T) {
	rt := newRuntime()
	dir := t.TempDir()
	s := newShipper(t, rt, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := rt.add("aaaaaaaaaaaaaaaa", "web", "running", time.Now())
	rt.write(c.ID, "one", "two")
	if err := s.scan(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return len(stored(t, s)) == 2 })

	// The last thing it says, then it is removed.
	rt.write(c.ID, "three")
	s.Finish(ctx, c)
	rt.mu.Lock()
	rt.containers = nil
	rt.mu.Unlock()
	if got := stored(t, s); !slices.Equal(got, []string{"one", "two", "three"}) {
		t.Errorf("stored %q", got)
	}
}

func TestARestartedShipperReadsOnWhereItStopped(t *testing.T) {
	rt := newRuntime()
	dir := t.TempDir()
	s := newShipper(t, rt, dir)
	c := rt.add("bbbbbbbbbbbbbbbb", "web", "exited", time.Now())
	rt.write(c.ID, "one", "two")
	s.Finish(context.Background(), c)
	s.save()
	s.Store.Close()

	rt.write(c.ID, "three")
	s = newShipper(t, rt, dir)
	s.Finish(context.Background(), c)
	if got := stored(t, s); !slices.Equal(got, []string{"one", "two", "three"}) {
		t.Errorf("stored %q", got)
	}
}

func TestOnlyContainersFromBeforeAreReadFromTheirEnd(t *testing.T) {
	s := newShipper(t, newRuntime(), t.TempDir())
	if o := s.options("old", time.Now().Add(-time.Hour).Unix(), true); o.Tail != backfillLines || !o.Follow {
		t.Errorf("an old container: %+v", o)
	}
	if o := s.options("new", time.Now().Add(time.Second).Unix(), true); o.Tail != 0 || !o.Since.IsZero() {
		t.Errorf("a new container: %+v", o)
	}
}

func accessJSON(at time.Time, host, uri string, status int) string {
	return `{"level":"info","ts":"` + at.UTC().Format(time.RFC3339Nano) + `","logger":"http.log.access.dokforge","msg":"handled request",` +
		`"request":{"remote_ip":"172.18.0.1","client_ip":"203.0.113.9","proto":"HTTP/2.0","method":"GET","host":"` + host +
		`","uri":"` + uri + `"},"bytes_read":0,"duration":0.012345,"size":512,"status":` + strings.TrimSpace(string(mustJSON(status))) + "}\n"
}

func mustJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestParseAccess(t *testing.T) {
	at := time.Date(2026, 12, 13, 10, 0, 0, 5000, time.UTC)
	got, req, line, ok := parseAccess([]byte(accessJSON(at, "Shop.example.com:443", "/cart?token=secret", 404)))
	if !ok || !got.Equal(at) || req.Host != "shop.example.com" {
		t.Fatalf("%v %v %v", got, req, ok)
	}
	want := `{"method":"GET","host":"shop.example.com","path":"/cart","status":404,"duration_ms":12.35,"bytes":512,"ip":"203.0.113.9","proto":"HTTP/2.0"}`
	if line != want {
		t.Errorf("stored %s", line)
	}
	if got, _, _, ok := parseAccess([]byte(`{"ts":1765620000.5,"request":{"method":"GET","host":"a"}}`)); !ok || got.UnixMilli() != 1765620000500 {
		t.Errorf("a number for the time: %v %v", got, ok)
	}
	// The proxy names the visitor when somebody stands between them.
	if _, _, line, ok := parseAccess([]byte(`{"ts":1765620000.5,"visitor":"198.51.100.7","request":{"client_ip":"104.16.0.1","method":"GET","host":"a"}}`)); !ok || !strings.Contains(line, `"ip":"198.51.100.7"`) {
		t.Errorf("a visitor through Cloudflare: %s", line)
	}
	for _, bad := range []string{"", "{}", "not json", `{"ts":"yesterday","request":{"method":"GET"}}`} {
		if _, _, _, ok := parseAccess([]byte(bad)); ok {
			t.Errorf("%q was taken", bad)
		}
	}
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestTheRequestLogIsFollowedAndKeptPerWorkload(t *testing.T) {
	dir := t.TempDir()
	s := newShipper(t, newRuntime(), dir)
	path := filepath.Join(dir, "access.log")
	s.access.path = path
	s.Hosts = func() map[string]string { return map[string]string{"shop.example.com": "web"} }
	now := time.Now()
	first := accessJSON(now, "shop.example.com", "/1", 200)
	appendFile(t, path, first+accessJSON(now.Add(time.Millisecond), "unknown.example.com", "/no", 200))
	half := accessJSON(now.Add(2*time.Millisecond), "shop.example.com", "/2", 500)
	appendFile(t, path, half[:20])
	s.access.read(s.takeAccess)
	appendFile(t, path, half[20:])
	s.access.read(s.takeAccess)
	got := stored(t, s)
	if len(got) != 2 || !strings.Contains(got[0], `"path":"/1"`) || !strings.Contains(got[1], `"status":500`) {
		t.Fatalf("stored %q", got)
	}
	// Restarted, it reads the file again from the start and takes only the
	// new request.
	s.save()
	s.Store.Close()
	s = newShipper(t, newRuntime(), dir)
	s.access.path = path
	s.Hosts = func() map[string]string { return map[string]string{"shop.example.com": "web"} }
	appendFile(t, path, accessJSON(now.Add(time.Second), "shop.example.com", "/3", 200))
	s.access.read(s.takeAccess)
	if got := stored(t, s); len(got) != 3 || !strings.Contains(got[2], `"path":"/3"`) {
		t.Errorf("after a restart: %q", got)
	}
}

// A path that another service answers counts for that one where its logs are
// kept here, and for the domain's own otherwise.
func TestRequestsOfAPathAreItsServices(t *testing.T) {
	dir := t.TempDir()
	s := newShipper(t, newRuntime(), dir)
	s.access.path = filepath.Join(dir, "access.log")
	s.mu.Lock()
	s.owners["api"] = "svc_api"
	s.mu.Unlock()
	s.Hosts = func() map[string]string { return map[string]string{"shop.example.com": "web"} }
	s.Paths = func(host, path string) (string, bool) {
		switch {
		case strings.HasPrefix(path, "/api"):
			return "api", false
		case strings.HasPrefix(path, "/far"):
			return "far", false
		case strings.HasPrefix(path, "/down"):
			return "api", true
		}
		return "", false
	}
	now := time.Now()
	var text string
	for i, path := range []string{"/", "/api/users", "/api/orders", "/far/away", "/down"} {
		text += accessJSON(now.Add(time.Duration(i)*time.Millisecond), "shop.example.com", path, 200)
	}
	appendFile(t, s.access.path, text)
	s.access.read(s.takeAccess)
	got := map[string]uint64{}
	for _, w := range s.Traffic.Take(now.Add(time.Minute).Unix()) {
		for name, c := range w {
			got[name] += c.Requests()
		}
	}
	if len(got) != 2 || got["web"] != 2 || got["api"] != 2 {
		t.Fatalf("counted %v", got)
	}
}

func TestRequestsAreCountedByMinuteAndPage(t *testing.T) {
	dir := t.TempDir()
	s := newShipper(t, newRuntime(), dir)
	s.access.path = filepath.Join(dir, "access.log")
	s.Hosts = func() map[string]string {
		return map[string]string{"shop.example.com": "web", "closed.example.com": "web"}
	}
	s.Maintained = func(host string) bool { return host == "closed.example.com" }
	now := time.Now()
	text := accessJSON(now.Add(-time.Hour), "shop.example.com", "/old", 200)
	for i, status := range []int{200, 200, 404, 503} {
		text += accessJSON(now.Add(time.Duration(i)*time.Millisecond), "shop.example.com", "/orders/"+strconv.Itoa(i), status)
	}
	text += accessJSON(now.Add(time.Second), "shop.example.com", "/", 200)
	text += accessJSON(now.Add(2*time.Second), "closed.example.com", "/", 503)
	appendFile(t, s.access.path, text)
	s.access.read(s.takeAccess)

	var total traffic.Counts
	for _, w := range s.Traffic.Take(now.Add(time.Minute).Unix()) {
		if len(w) != 1 {
			t.Fatalf("counted %v", w)
		}
		total.Merge(*w["web"])
	}
	// The maintenance page's answer is not the service's.
	if total.OK != 4 || total.ClientErrors != 1 || total.ServerErrors != 1 {
		t.Fatalf("counted %+v", total)
	}

	got, err := s.TrafficPages(context.Background(), &agentv1.TrafficPagesRequest{ServiceId: "svc_web", SinceNanos: now.Add(-time.Minute).UnixNano()})
	if err != nil {
		t.Fatal(err)
	}
	if p := got.GetPages(); len(p) != 2 || p[0].GetPath() != "/orders/:id" || p[0].GetMethod() != "GET" ||
		p[0].GetCounts().GetOk() != 2 || p[0].GetCounts().GetServerErrors() != 1 || p[1].GetPath() != "/" || got.GetMoreBeforeNanos() != 0 {
		t.Fatalf("pages = %v", got)
	}
	if none, err := s.TrafficPages(context.Background(), &agentv1.TrafficPagesRequest{ServiceId: "svc_other"}); err != nil || len(none.GetPages()) != 0 {
		t.Fatalf("another service's pages = %v %v", none, err)
	}
}

func TestTheRequestLogIsRemovedOnlyWellAfterItIsSwitchedOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	appendFile(t, path, "x\n")
	tail := &accessTail{path: path}
	tail.discard()
	if _, err := os.Stat(path); err != nil {
		t.Fatal("removed at once")
	}
	tail.offSince = time.Now().Add(-accessRemoveAfter)
	tail.discard()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("not removed")
	}
}

// endpoint records what a drain posts.
type endpoint struct {
	mu     sync.Mutex
	status int
	bodies []string
	header http.Header
}

func (e *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.header = r.Header.Clone()
	if e.status != 0 {
		w.WriteHeader(e.status)
		_, _ = io.WriteString(w, "no thanks")
		return
	}
	e.bodies = append(e.bodies, string(body))
}

func (e *endpoint) records(t *testing.T) []Record {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Record
	for _, body := range e.bodies {
		for line := range strings.Lines(body) {
			var r Record
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatalf("not NDJSON: %q", body)
			}
			out = append(out, r)
		}
	}
	return out
}

func startDrains(t *testing.T, s *Shipper, settings *agentv1.LogSettings) context.CancelFunc {
	t.Helper()
	s.drains.every = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	s.drains.start(ctx)
	s.drains.configure(settings)
	t.Cleanup(func() {
		cancel()
		s.drains.wait()
	})
	return cancel
}

func TestDrainsGetTheLinesTheyAskFor(t *testing.T) {
	app, requests := &endpoint{}, &endpoint{}
	appSrv, reqSrv := httptest.NewServer(app), httptest.NewServer(requests)
	defer appSrv.Close()
	defer reqSrv.Close()
	s := newShipper(t, newRuntime(), t.TempDir())
	startDrains(t, s, &agentv1.LogSettings{
		ServerName: "node-1",
		Sources: []*agentv1.LogSource{
			{ServiceId: "svc_web", Workload: "web", Project: "shop", Environment: "production", Service: "web"},
			{ServiceId: "svc_blog", Workload: "blog", Project: "blog", Environment: "production", Service: "web"},
		},
		Drains: []*agentv1.LogDrain{
			{Id: "a", Url: appSrv.URL, App: true, Projects: []string{"shop"}, Headers: map[string]string{"Authorization": "Bearer t"}},
			{Id: "b", Url: reqSrv.URL, Http: true},
		},
	})
	s.take(logstore.Entry{Time: time.Now(), Stream: logstore.Stderr, Owner: "svc_web", Workload: "web", Container: "abc", Line: `{"level":"error"}`})
	s.take(logstore.Entry{Time: time.Now(), Stream: logstore.Stdout, Owner: "svc_blog", Workload: "blog", Line: "another project's"})
	s.take(logstore.Entry{Time: time.Now(), Stream: logstore.HTTP, Owner: "svc_blog", Workload: "blog", Line: `{"status":200}`})
	eventually(t, func() bool { return len(app.records(t)) == 1 && len(requests.records(t)) == 1 })
	r := app.records(t)[0]
	if r.Project != "shop" || r.Service != "web" || r.Server != "node-1" || r.Stream != "stderr" || r.Container != "abc" || r.Fields["level"] != "error" {
		t.Errorf("record = %+v", r)
	}
	if got := app.header.Get("Authorization"); got != "Bearer t" || app.header.Get("Content-Type") != "application/x-ndjson" {
		t.Errorf("headers = %v", app.header)
	}
	if got := requests.records(t)[0]; got.Stream != "http" || got.Project != "blog" {
		t.Errorf("request = %+v", got)
	}
}

func TestADrainThatFailsIsRetried(t *testing.T) {
	e := &endpoint{status: http.StatusBadGateway}
	srv := httptest.NewServer(e)
	defer srv.Close()
	s := newShipper(t, newRuntime(), t.TempDir())
	startDrains(t, s, &agentv1.LogSettings{Drains: []*agentv1.LogDrain{{Id: "a", Url: srv.URL + "/in/secret", App: true}}})
	s.take(logstore.Entry{Time: time.Now(), Stream: logstore.Stdout, Workload: "web", Line: "keep me"})
	eventually(t, func() bool { st := s.drains.status(); return st[0].Error != "" })
	// The endpoint's own words are left out, and so is the URL's path.
	if msg := s.drains.status()[0].Error; !strings.HasSuffix(msg, "answered 502 Bad Gateway") || strings.Contains(msg, "secret") {
		t.Errorf("error = %q", msg)
	}
	e.mu.Lock()
	e.status = 0
	e.mu.Unlock()
	eventually(t, func() bool { return len(e.records(t)) == 1 })
	eventually(t, func() bool { st := s.drains.status()[0]; return st.Sent == 1 && st.Error == "" && st.Dropped == 0 })
}

func TestARemovedDrainGetsNothingMore(t *testing.T) {
	e := &endpoint{}
	srv := httptest.NewServer(e)
	defer srv.Close()
	s := newShipper(t, newRuntime(), t.TempDir())
	s.drains.every = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.drains.start(ctx)
	s.drains.configure(&agentv1.LogSettings{Drains: []*agentv1.LogDrain{{Id: "a", Url: srv.URL, App: true}}})
	time.Sleep(100 * time.Millisecond) // until it is waiting for lines
	s.take(logstore.Entry{Time: time.Now(), Stream: logstore.Stdout, Workload: "web", Line: "queued"})
	s.drains.configure(&agentv1.LogSettings{})
	s.drains.wait()
	if got := e.records(t); len(got) != 0 {
		t.Errorf("sent %v", got)
	}
}

func TestADrainsQueueIsBounded(t *testing.T) {
	s := newShipper(t, newRuntime(), t.TempDir())
	s.drains.every = time.Hour
	d := &drain{cfg: &agentv1.LogDrain{Id: "a", App: true}, wake: make(chan struct{}, 1), cancel: func() {}}
	s.drains.list = map[string]*drain{"a": d}
	line := strings.Repeat("x", 60_000)
	for range 500 {
		s.drains.offer(logstore.Entry{Stream: logstore.Stdout, Workload: "web", Line: line})
	}
	if d.bytes > drainQueueBytes || d.dropped == 0 || len(d.queue)+int(d.dropped) != 500 {
		t.Errorf("%d bytes, %d queued, %d dropped", d.bytes, len(d.queue), d.dropped)
	}
	batch, _ := s.drains.take(d)
	if len(batch) == 0 || len(batch)*len(line) > drainBatchBytes {
		t.Errorf("a batch of %d", len(batch))
	}
}

func TestPostAsAJSONArrayFollowsNoRedirect(t *testing.T) {
	var got []Record
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/move" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	d := &agentv1.LogDrain{Url: srv.URL, Format: "json"}
	if err := Post(context.Background(), nil, "t", d, []Record{{Message: "a"}, {Message: "b"}}); err != nil || len(got) != 2 {
		t.Fatalf("%v %v", err, got)
	}
	d.Url = srv.URL + "/move"
	if err := Post(context.Background(), nil, "t", d, got); err == nil {
		t.Error("a redirect passed for success")
	}
}

func TestLinesThatAreNotUTF8CanStillBeSearched(t *testing.T) {
	rt := newRuntime()
	dir := t.TempDir()
	s := newShipper(t, rt, dir)
	c := rt.add("cccccccccccccccc", "web", "exited", time.Now())
	// Latin-1, half a character at each end as a cut long line has, and a
	// long line cut through a character.
	rt.write(c.ID, "caf\xe9 au lait", "\xa9 and \xc3", strings.Repeat("x", logstore.MaxLine-1)+"é")
	s.Finish(context.Background(), c)
	// A line stored before lines were cleaned.
	s.Store.Append(logstore.Entry{Time: time.Now(), Stream: logstore.Stdout, Owner: "svc_web", Workload: "web", Line: "old \xff line"})

	reply, err := s.Search(context.Background(), &agentv1.LogSearchRequest{ServiceId: "svc_web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proto.Marshal(reply); err != nil {
		t.Fatalf("the reply cannot be sent: %v", err)
	}
	var got []string
	for _, e := range reply.GetEntries() {
		got = append(got, e.GetLine())
	}
	if len(got) != 4 || got[0] != "caf\uFFFD au lait" || got[1] != "\uFFFD and \uFFFD" ||
		got[2] != strings.Repeat("x", logstore.MaxLine-1) || got[3] != "old \uFFFD line" {
		t.Errorf("lines = %.60q", got)
	}
}

func TestSearchesAreBounded(t *testing.T) {
	s := newShipper(t, newRuntime(), t.TempDir())
	for range maxSearches {
		s.searches <- struct{}{}
	}
	if _, err := s.Search(context.Background(), &agentv1.LogSearchRequest{ServiceId: "svc_web"}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("with %d under way: %v", maxSearches, err)
	}
	<-s.searches
	if _, err := s.Search(context.Background(), &agentv1.LogSearchRequest{ServiceId: "svc_web", BudgetMillis: 1000}); err != nil {
		t.Error(err)
	}
	if len(s.searches) != maxSearches-1 {
		t.Errorf("%d places taken after a search", len(s.searches))
	}
}

func TestAContainerKeepsItsServiceWhenTheNameIsReused(t *testing.T) {
	rt := newRuntime()
	dir := t.TempDir()
	s := newShipper(t, rt, dir)
	ctx := context.Background()
	c := rt.add("dddddddddddddddd", "web", "exited", time.Now())
	rt.write(c.ID, "mine")
	s.Finish(ctx, c)
	s.save()
	s.Store.Close()

	// Restarted, and the name is now another service's.
	s = newShipper(t, rt, dir)
	s.learn(&agentv1.LogSettings{Sources: []*agentv1.LogSource{{Workload: "web", ServiceId: "svc_new"}}})
	s.Settings = func() *agentv1.LogSettings { return nil }
	rt.write(c.ID, "still mine")
	s.Finish(ctx, c)
	if got := stored(t, s); !slices.Equal(got, []string{"mine", "still mine"}) {
		t.Errorf("stored %q", got)
	}
}

func TestAContainerIsNotReadUntilItsServiceIsKnown(t *testing.T) {
	rt := newRuntime()
	s := newShipper(t, rt, t.TempDir())
	c := rt.add("eeeeeeeeeeeeeeee", "unknown", "running", time.Now())
	rt.write(c.ID, "hello")
	if err := s.scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	following, cursors := len(s.followers), len(s.cursors)
	s.mu.Unlock()
	if following != 0 || cursors != 0 {
		t.Errorf("following %d, %d cursors", following, cursors)
	}
}

func TestLinesAreCountedOverTimeByHowBadTheyAre(t *testing.T) {
	s := newShipper(t, newRuntime(), t.TempDir())
	at := time.Now().Add(-10 * time.Minute).Truncate(time.Minute)
	for i, line := range []string{"ready", "level=error msg=no", "level=warn msg=low", "level=error msg=no", "level=info msg=yes"} {
		s.Store.Append(logstore.Entry{Owner: "svc_web", Workload: "web", Stream: logstore.Stdout, Time: at.Add(time.Duration(i) * 30 * time.Second), Line: line})
	}
	req := &agentv1.LogCountsRequest{StepNanos: int64(time.Minute), Search: &agentv1.LogSearchRequest{ServiceId: "svc_web",
		SinceNanos: at.UnixNano(), UntilNanos: at.Add(3 * time.Minute).UnixNano()}}
	got, err := s.Counts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.GetLines(), []uint32{2, 2, 1}) || !slices.Equal(got.GetErrors(), []uint32{1, 1, 0}) || !slices.Equal(got.GetWarnings(), []uint32{0, 1, 0}) {
		t.Errorf("counts = %v", got)
	}
	req.Search.Level = "warn"
	req.Search.Fields = []*agentv1.LogFieldFilter{{Field: "msg", Op: "=", Value: "no"}}
	if got, err := s.Counts(t.Context(), req); err != nil || !slices.Equal(got.GetLines(), []uint32{1, 1, 0}) {
		t.Errorf("only the bad ones = %v %v", got, err)
	}
	found, err := s.Search(t.Context(), &agentv1.LogSearchRequest{ServiceId: "svc_web", Level: "warn"})
	if err != nil || len(found.GetEntries()) != 3 {
		t.Errorf("a search of warnings = %v %v", found, err)
	}
	req.StepNanos = int64(time.Second / 2)
	if _, err := s.Counts(t.Context(), req); err == nil {
		t.Error("more steps than there may be were counted")
	}
}

// A request that is followed is told on and stored with its number; one that
// is not says nothing of it. Where request logs are off, only the first is
// done.
func TestFollowedRequestsAreToldOn(t *testing.T) {
	const trace = "0af7651916cd43dd8448eb211c80319c"
	for _, off := range []bool{false, true} {
		dir := t.TempDir()
		s := newShipper(t, newRuntime(), dir)
		s.access.path = filepath.Join(dir, "access.log")
		s.Hosts = func() map[string]string { return map[string]string{"shop.example.com": "web"} }
		var told []tracing.Request
		s.Trace = func(r tracing.Request) { told = append(told, r) }
		s.httpOff = off
		now := time.Now()
		for i, flag := range []string{"01", "00"} {
			line := accessJSON(now.Add(time.Duration(i)*time.Millisecond), "shop.example.com", "/cart?token=secret", 200)
			appendFile(t, s.access.path, `{"trace":"00-`+trace+`-b7ad6b7169203331-`+flag+`",`+line[1:])
		}
		s.access.read(s.takeAccess)
		if len(told) != 1 || told[0].Workload != "web" || told[0].Path != "/cart" || told[0].Status != 200 || !told[0].End.Equal(now.Truncate(time.Microsecond)) && told[0].End.Sub(now).Abs() > time.Millisecond {
			t.Errorf("off %v: told %+v", off, told)
		}
		got := stored(t, s)
		if off {
			if len(got) != 0 {
				t.Errorf("stored although off: %q", got)
			}
			continue
		}
		if len(got) != 2 || !strings.Contains(got[0], `"trace":"`+trace+`"`) || strings.Contains(got[1], "trace") {
			t.Errorf("stored %q", got)
		}
	}
}
