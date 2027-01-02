package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/uptime"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Sleeping apps: a workload whose domains had no visitor for a while is
// stopped, and its next visitor waits while it starts again. See
// docs/adr/0070-sleeping-apps.md.
const (
	sleepTick = 5 * time.Second
	// wakePoll is how often a waking container is asked whether it answers.
	wakePoll = 100 * time.Millisecond
	// wakePage is how long a browser waits before it gets a page that says
	// the app is waking up, and tries again by itself.
	wakePage = 12 * time.Second
	// drainTime is what open requests get to finish when the agent stops.
	drainTime = 5 * time.Second
)

// SleepSocket is the name, in the proxy's directory, of the socket the agent
// takes the requests to workloads that may sleep on.
const SleepSocket = "sleep.sock"

// SleepRuntime is what a Sleeper needs of Docker; *docker.Client and every
// Runtime implement it.
type SleepRuntime interface {
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	InspectContainer(ctx context.Context, id string) (docker.ContainerDetails, error)
}

// Sleeper passes on the requests to workloads that may sleep, so it knows
// when each last had a visitor, and stops and starts their containers. The
// reconciler leaves a container that sleeps as it is. It works without the
// control plane. A nil *Sleeper lets nothing sleep.
type Sleeper struct {
	Runtime SleepRuntime
	// Pauses are workloads something else holds stopped: they are neither
	// stopped nor started.
	Pauses *Pauses
	// Probe checks whether a container answers; HTTPProbe by default.
	Probe func(context.Context, ProbeTarget) error
	// Wake, if set, runs a reconcile pass soon, to report a change.
	Wake func()
	// File remembers which containers sleep while the agent restarts.
	File        string
	StopTimeout time.Duration
	Log         *slog.Logger
	Now         func() time.Time

	mu    sync.Mutex
	apps  map[string]*sleepApp // by workload
	hosts map[string]hostRoute // by domain
	// kept are the containers that slept when the agent last stopped, by
	// workload, until the first pass takes them over.
	kept map[string]keptSleep

	proxyOnce sync.Once
	proxy     *httputil.ReverseProxy
}

type hostRoute struct {
	workload string
	port     uint32
}

type keptSleep struct {
	Container string `json:"container"`
	Since     int64  `json:"since"`
}

// sleepApp is a workload that may sleep.
type sleepApp struct {
	name      string
	idle      time.Duration
	container string // the name of the container serving it
	network   string
	check     probeSpec
	grace     time.Duration // how long it gets to answer once started
	// settled is true while its container runs the version it should: an
	// older one, kept because a deploy failed or goes on, does not sleep.
	settled bool

	ip     string
	open   int       // requests and shells going on
	last   time.Time // when it last had one
	asleep time.Time // since when it sleeps; zero while awake
	// busy is closed when the stop or start going on ends.
	busy  chan struct{}
	err   error // of the last start
	woken time.Time
	took  time.Duration
	wakes int
}

func (s *Sleeper) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sleeper) poke() {
	if s.Wake != nil {
		s.Wake()
	}
}

// Load reads which containers slept when the agent last stopped. Call it
// before the first pass.
func (s *Sleeper) Load() {
	raw, err := os.ReadFile(s.File)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := json.Unmarshal(raw, &s.kept); err != nil {
		s.Log.Warn("read which apps sleep", "err", err)
	}
}

// save writes down which containers sleep. Call it with s.mu held.
func (s *Sleeper) save() {
	if s.File == "" {
		return
	}
	out := maps.Clone(s.kept)
	if out == nil {
		out = map[string]keptSleep{}
	}
	for name, a := range s.apps {
		if !a.asleep.IsZero() {
			out[name] = keptSleep{Container: a.container, Since: a.asleep.Unix()}
		}
	}
	raw, err := json.Marshal(out)
	if err == nil {
		err = fileutil.WriteAtomic(s.File, raw, 0o600)
	}
	if err != nil {
		// They would all wake when the agent restarts, no more.
		s.Log.Warn("write down which apps sleep", "err", err)
	}
}

// Asleep reports whether a workload's container is stopped because it
// sleeps, or is being stopped or started for that.
func (s *Sleeper) Asleep(name, container string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.apps[name]; a != nil {
		return a.container == container && !a.asleep.IsZero()
	}
	k, ok := s.kept[name]
	return ok && k.Container == container
}

// started checks a container that is said to sleep but was seen running, as
// when someone started it by hand: it is awake then.
func (s *Sleeper) started(ctx context.Context, name string) {
	s.mu.Lock()
	a := s.apps[name]
	if a == nil || a.busy != nil || a.asleep.IsZero() {
		s.mu.Unlock()
		return
	}
	container, since := a.container, a.asleep
	s.mu.Unlock()
	// The list it was seen running in may be older than its stop.
	d, err := s.Runtime.InspectContainer(ctx, container)
	if err != nil || !d.State.Running {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.busy == nil && a.asleep.Equal(since) {
		a.asleep, a.ip, a.last = time.Time{}, d.IP(a.network), s.now()
		s.save()
	}
}

// settle takes note that a workload is served by a container of the version
// it should run, so it may sleep after idle.
func (s *Sleeper) settle(spec workload.Spec, container, network string, r route, idle time.Duration) {
	if s == nil {
		return
	}
	check, err := probeFor(spec, r)
	if err != nil || check.none {
		check = probeSpec{port: r.port}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.app(spec.Name)
	if a.container != container {
		s.replace(a, container, "")
	}
	if a.idle != idle {
		// A shorter time does not send it to sleep at once.
		a.idle, a.last = idle, s.now()
	}
	a.network, a.check, a.grace, a.settled = network, check, time.Duration(spec.HealthTimeout())*time.Second, true
}

// app returns what is known about a workload, new if nothing is. Call it
// with s.mu held.
func (s *Sleeper) app(name string) *sleepApp {
	a := s.apps[name]
	if a == nil {
		a = &sleepApp{name: name, last: s.now()}
		if k, ok := s.kept[name]; ok {
			a.container, a.asleep = k.Container, time.Unix(k.Since, 0)
			delete(s.kept, name)
		}
		if s.apps == nil {
			s.apps = map[string]*sleepApp{}
		}
		s.apps[name] = a
	}
	return a
}

// find returns a workload that may sleep, or nil. Call it with s.mu held.
func (s *Sleeper) find(name string) *sleepApp {
	if _, ok := s.kept[name]; ok {
		return s.app(name)
	}
	return s.apps[name]
}

// replace moves a workload to another container, which runs. Call it with
// s.mu held.
func (s *Sleeper) replace(a *sleepApp, container, ip string) {
	slept := !a.asleep.IsZero()
	a.container, a.ip, a.settled, a.asleep, a.last = container, ip, false, time.Time{}, s.now()
	if slept {
		s.save()
	}
}

// unsettle keeps a workload awake for now.
func (s *Sleeper) unsettle(name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.apps[name]; a != nil {
		a.settled = false
	}
}

// drop forgets a workload: it no longer sleeps, or no longer runs here. A
// stop or start that goes on ends first.
func (s *Sleeper) drop(name string) {
	if s == nil {
		return
	}
	for {
		s.mu.Lock()
		a := s.apps[name]
		if a == nil || a.busy == nil {
			_, had := s.kept[name]
			had = had || a != nil && !a.asleep.IsZero()
			delete(s.apps, name)
			delete(s.kept, name)
			if had {
				s.save()
			}
			s.mu.Unlock()
			return
		}
		busy := a.busy
		s.mu.Unlock()
		<-busy
	}
}

// tidy forgets workloads that are gone.
func (s *Sleeper) tidy(wanted map[string]bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var gone []string
	for name := range s.apps {
		if !wanted[name] {
			gone = append(gone, name)
		}
	}
	for name := range s.kept {
		if !wanted[name] {
			gone = append(gone, name)
		}
	}
	s.mu.Unlock()
	for _, name := range gone {
		s.drop(name)
	}
}

// sleepRoute is a domain of a workload that may sleep, with the container
// that serves it, and that one's address if it runs.
type sleepRoute struct {
	domain, workload string
	port             uint32
	container, ip    string
}

// setRoutes replaces the domains, as when a rollout moves traffic to a new
// container.
func (s *Sleeper) setRoutes(routes []sleepRoute) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hosts = make(map[string]hostRoute, len(routes))
	for _, r := range routes {
		s.hosts[strings.ToLower(r.domain)] = hostRoute{workload: r.workload, port: r.port}
		a := s.app(r.workload)
		switch {
		case a.container != r.container:
			s.replace(a, r.container, r.ip)
		case r.ip != "" && a.asleep.IsZero() && a.busy == nil:
			a.ip = r.ip
		}
	}
}

// status says when a workload slept, or nil if it may not sleep.
func (s *Sleeper) status(name string) *agentv1.SleepStatus {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.apps[name]
	if a == nil {
		return nil
	}
	out := &agentv1.SleepStatus{WakeMillis: uint32(a.took.Milliseconds())}
	if !a.asleep.IsZero() {
		out.AsleepSince = a.asleep.Unix()
	}
	if !a.woken.IsZero() {
		out.WokenAt = a.woken.Unix()
	}
	return out
}

// failure says why a sleeping workload did not wake for its last visitor, or
// nothing. That a backup holds it is no failure.
func (s *Sleeper) failure(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.apps[name]; a != nil && a.err != nil && !errors.Is(a.err, errPaused) && !a.asleep.IsZero() {
		return "it did not wake for a visitor: " + a.err.Error()
	}
	return ""
}

// wakeCount changes each time a workload wakes: its container may then have
// another address.
func (s *Sleeper) wakeCount(name string) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.apps[name]; a != nil {
		return a.wakes
	}
	return 0
}

// Run puts idle workloads to sleep until ctx ends.
func (s *Sleeper) Run(ctx context.Context) {
	t := time.NewTicker(sleepTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Check(ctx)
		}
	}
}

// Check stops the workloads that have been idle for long enough.
func (s *Sleeper) Check(ctx context.Context) {
	s.mu.Lock()
	var idle []*sleepApp
	for _, a := range s.apps {
		if !a.settled || !a.asleep.IsZero() || a.busy != nil || a.open > 0 || a.container == "" ||
			a.idle <= 0 || s.now().Sub(a.last) < a.idle {
			continue
		}
		if _, held := s.Pauses.Paused(a.name); held {
			continue
		}
		// From here on a visitor waits for the stop, then wakes it.
		a.busy, a.asleep, a.err = make(chan struct{}), s.now(), nil
		idle = append(idle, a)
	}
	if len(idle) > 0 {
		// Before they stop, so that an agent that restarts meanwhile knows.
		s.save()
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	for _, a := range idle {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.stop(ctx, a)
		}()
	}
	wg.Wait()
	if len(idle) > 0 {
		s.poke()
	}
}

func (s *Sleeper) stop(ctx context.Context, a *sleepApp) {
	err := s.Runtime.StopContainer(ctx, a.container, s.StopTimeout)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		// Awake still, as far as anyone knows: starting it does no harm.
		a.asleep, a.last = time.Time{}, s.now()
		s.save()
		s.Log.Warn("idle app not put to sleep", "workload", a.name, "err", err)
	} else {
		a.ip = ""
		s.Log.Info("idle app put to sleep", "workload", a.name, "after", a.idle)
	}
	close(a.busy)
	a.busy = nil
}

// errPaused is why a workload does not wake while a backup holds it.
var errPaused = errors.New("it is stopped for a backup")

// rouse returns once a workload is awake, starting it if it sleeps. However
// many ask, it starts once. The error is why it did not, or ctx's.
func (s *Sleeper) rouse(ctx context.Context, a *sleepApp) error {
	s.mu.Lock()
	for {
		if a.busy == nil {
			if a.asleep.IsZero() {
				s.mu.Unlock()
				return nil
			}
			a.busy = make(chan struct{})
			// Not the first visitor's context: the others wait for it too.
			go s.start(context.WithoutCancel(ctx), a)
		}
		busy := a.busy
		s.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return ctx.Err()
		}
		s.mu.Lock()
		if a.err != nil && a.busy == nil && !a.asleep.IsZero() {
			err := a.err
			s.mu.Unlock()
			return err
		}
	}
}

// start starts a sleeping workload's container and waits until it answers.
func (s *Sleeper) start(ctx context.Context, a *sleepApp) {
	s.mu.Lock()
	a.err = nil
	container, network, check, grace := a.container, a.network, a.check, a.grace
	began := s.now()
	s.mu.Unlock()
	if grace <= 0 {
		grace = time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, grace)
	defer cancel()

	started, ip, err := s.startContainer(ctx, a.name, container, network, check)

	s.mu.Lock()
	if started {
		a.asleep, a.ip, a.last, a.woken, a.took = time.Time{}, ip, s.now(), s.now(), s.now().Sub(began)
		a.wakes++
		s.save()
	}
	a.err = err
	close(a.busy)
	a.busy = nil
	s.mu.Unlock()
	switch {
	case !started:
		s.Log.Warn("sleeping app not started", "workload", a.name, "err", err)
	case err != nil:
		s.Log.Warn("sleeping app started but does not answer yet", "workload", a.name, "err", err)
	default:
		s.Log.Info("sleeping app woken", "workload", a.name, "took", a.took)
	}
	s.poke()
}

// startContainer starts a container and waits until it answers or ctx ends.
// Once it is started it counts as awake even when it does not answer: the
// rest is for the reconciler to look after, as with any app.
func (s *Sleeper) startContainer(ctx context.Context, name, container, network string, check probeSpec) (started bool, ip string, err error) {
	// A backup that copies its files starts nothing until it is done.
	for {
		if _, held := s.Pauses.Paused(name); !held {
			break
		}
		if !pause(ctx, 500*time.Millisecond) {
			return false, "", errPaused
		}
	}
	if err := s.Runtime.StartContainer(ctx, container); err != nil {
		return false, "", fmt.Errorf("start: %w", err)
	}
	if _, held := s.Pauses.Paused(name); held {
		// One began meanwhile, and may not have seen it start.
		if err := s.Runtime.StopContainer(ctx, container, s.StopTimeout); err != nil {
			return true, "", err
		}
		return false, "", errPaused
	}
	probe := s.Probe
	if probe == nil {
		probe = HTTPProbe
	}
	last := errors.New("no answer")
	for {
		if d, err := s.Runtime.InspectContainer(ctx, container); err == nil && d.State.Running {
			if ip = d.IP(network); ip != "" {
				if check.port == 0 {
					return true, ip, nil // nothing is known to ask
				}
				err := probe(ctx, ProbeTarget{Address: net.JoinHostPort(ip, strconv.Itoa(check.port)),
					Path: check.path, Host: check.host, Strict: check.strict})
				if err == nil {
					return true, ip, nil
				}
				if ctx.Err() == nil {
					last = err
				}
			}
		}
		if !pause(ctx, wakePoll) {
			return true, ip, last
		}
	}
}

// pause waits for d, and reports false if ctx ends first.
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// Rouse wakes a workload if it sleeps, and returns once it answers.
func (s *Sleeper) Rouse(ctx context.Context, name string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	a := s.find(name)
	s.mu.Unlock()
	if a == nil {
		return nil
	}
	if err := s.rouse(ctx, a); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a.last = s.now()
	return nil
}

// Hold wakes a workload and keeps it awake until release is called, as for a
// shell in it.
func (s *Sleeper) Hold(ctx context.Context, name string) (release func(), err error) {
	if s == nil {
		return func() {}, nil
	}
	s.mu.Lock()
	a := s.find(name)
	if a == nil {
		s.mu.Unlock()
		return func() {}, nil
	}
	a.open++
	s.mu.Unlock()
	release = sync.OnceFunc(func() { s.leave(a) })
	if err := s.rouse(ctx, a); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (s *Sleeper) leave(a *sleepApp) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.open--
	a.last = s.now()
}

// Listen opens the socket Caddy sends requests to, in dir, which only the
// agent may open.
func (s *Sleeper) Listen(dir string) (net.Listener, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, SleepSocket)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o666) // Caddy may run as another user
	return ln, nil
}

// Serve takes requests until ctx ends, and then lets the open ones finish
// for a moment.
func (s *Sleeper) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 30 * time.Second,
		ErrorLog: slog.NewLogLogger(s.Log.Handler(), slog.LevelDebug)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		stop, cancel := context.WithTimeout(context.Background(), drainTime)
		defer cancel()
		if srv.Shutdown(stop) != nil {
			srv.Close()
		}
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}

type targetKey struct{}

// ServeHTTP passes a request on to the workload its domain belongs to,
// waking it first.
func (s *Sleeper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	s.mu.Lock()
	to, ok := s.hosts[strings.ToLower(host)]
	a := s.apps[to.workload]
	if !ok || a == nil {
		s.mu.Unlock()
		http.Error(w, "No DokForge service has this domain.", http.StatusNotFound)
		return
	}
	if strings.HasPrefix(r.UserAgent(), uptime.AgentPrefix) {
		// DokForge's own checks neither wake it nor keep it awake.
		asleep := !a.asleep.IsZero()
		s.mu.Unlock()
		if asleep {
			w.Header().Set(uptime.AsleepHeader, "1")
			w.WriteHeader(http.StatusOK)
			return
		}
	} else {
		a.open++
		s.mu.Unlock()
		defer s.leave(a)
	}

	ctx := r.Context()
	page := wantsPage(r)
	if page {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, wakePage)
		defer cancel()
	}
	if err := s.rouse(ctx, a); err != nil {
		switch {
		case r.Context().Err() != nil: // the visitor left
		case ctx.Err() != nil:
			proxy.WriteWakingPage(w)
		default:
			w.Header().Set("Retry-After", "5")
			http.Error(w, "The app is asleep and did not start.", http.StatusServiceUnavailable)
		}
		return
	}
	s.mu.Lock()
	container, network, ip := a.container, a.network, a.ip
	s.mu.Unlock()
	if ip == "" {
		// Not told yet, as when the agent has just started.
		if d, err := s.Runtime.InspectContainer(r.Context(), container); err == nil {
			ip = d.IP(network)
		}
		if ip == "" {
			http.Error(w, "The app is not running.", http.StatusBadGateway)
			return
		}
		s.mu.Lock()
		if a.container == container && a.asleep.IsZero() {
			a.ip = ip
		}
		s.mu.Unlock()
	}
	addr := net.JoinHostPort(ip, strconv.FormatUint(uint64(to.port), 10))
	s.forward().ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), targetKey{}, addr)))
}

// wantsPage reports whether a request is a browser opening a page.
func wantsPage(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html") &&
		r.Header.Get("Upgrade") == ""
}

// forwarded are the headers Caddy sets, which are passed on as they are.
var forwarded = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded"}

// forward is the proxy to the address in a request's context. It changes
// nothing about a request: Caddy, in front of it, already did.
func (s *Sleeper) forward() *httputil.ReverseProxy {
	s.proxyOnce.Do(func() {
		s.proxy = &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				addr, _ := pr.In.Context().Value(targetKey{}).(string)
				pr.Out.URL = &url.URL{Scheme: "http", Host: addr, Path: pr.In.URL.Path, RawPath: pr.In.URL.RawPath,
					RawQuery: pr.In.URL.RawQuery, ForceQuery: pr.In.URL.ForceQuery}
				pr.Out.Host = pr.In.Host
				for _, h := range forwarded {
					if v, ok := pr.In.Header[h]; ok {
						pr.Out.Header[h] = slices.Clone(v)
					}
				}
			},
			// Straight through: an event stream must not wait for more.
			FlushInterval: -1,
			Transport: &http.Transport{
				Proxy:                 nil,
				DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
				DisableCompression:    true,
				MaxIdleConnsPerHost:   32,
				IdleConnTimeout:       90 * time.Second,
				ExpectContinueTimeout: time.Second,
			},
			ErrorLog: slog.NewLogLogger(s.Log.Handler(), slog.LevelDebug),
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				if r.Context().Err() == nil {
					s.Log.Debug("app did not take a request", "host", r.Host, "err", err)
				}
				w.WriteHeader(http.StatusBadGateway)
			},
		}
	})
	return s.proxy
}
