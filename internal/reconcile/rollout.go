package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/tracing"
	"github.com/Disdemon/Slipway/internal/workload"
)

// Defaults for rollouts. See docs/adr/0006-health-gated-deploys-and-rollback.md.
const (
	DefaultProbeInterval = time.Second
	// DefaultMinUptime is how long a container without any health check must
	// keep running to count as started.
	DefaultMinUptime = 5 * time.Second
	probeTimeout     = 2 * time.Second
)

// ProbeTarget is what a health probe checks.
type ProbeTarget struct {
	// Address is the container's IP and port.
	Address string
	// Path is the HTTP path to GET; empty means a TCP connect.
	Path string
	// Host is the Host header for an HTTP probe, the route's domain when the
	// check comes from one.
	Host string
	// Strict requires a 2xx or 3xx answer; otherwise any answer below 500
	// passes.
	Strict bool
	// Timeout is how long an answer may take; 0 means 2 seconds.
	Timeout time.Duration
}

// badAnswer is a probe that got an answer, but not a good one.
type badAnswer struct{ path, status string }

func (e *badAnswer) Error() string { return "GET " + e.path + " answered " + e.status }

// probeSpec is a health check worked out from a spec and its route, before
// the container has an address.
type probeSpec struct {
	none   bool // no probe: the container must stay up for MinUptime
	port   int
	path   string
	host   string
	strict bool
}

// route is the first route to a workload, if it has one.
type route struct {
	domain string
	port   int
}

// probeFor applies the rules in ADR-006.
func probeFor(spec workload.Spec, r route) (probeSpec, error) {
	h := spec.Health
	if h != nil && (h.Path != "" || h.Port != 0) {
		p := probeSpec{port: h.Port, path: h.Path, strict: h.Path != ""}
		if p.port == 0 {
			p.port = defaultPort(spec, r)
		}
		if p.port == 0 {
			return p, errors.New("the health check has a path but no port, and the service has no domain or published port to take it from")
		}
		if p.path != "" && r.port == p.port {
			p.host = r.domain
		}
		return p, nil
	}
	if r.port != 0 {
		return probeSpec{port: r.port, path: "/", host: r.domain}, nil
	}
	if port := defaultPort(spec, r); port != 0 {
		return probeSpec{port: port}, nil
	}
	return probeSpec{none: true}, nil
}

func defaultPort(spec workload.Spec, r route) int {
	if r.port != 0 {
		return r.port
	}
	for _, p := range spec.Normalized().Ports {
		if p.Protocol == "tcp" {
			return p.ContainerPort
		}
	}
	return 0
}

func (p probeSpec) String() string {
	switch {
	case p.none:
		return "container stays up"
	case p.path != "":
		return "GET " + p.path + " on port " + strconv.Itoa(p.port)
	default:
		return "TCP port " + strconv.Itoa(p.port)
	}
}

// HTTPProbe is the default probe: an HTTP GET, or a TCP connect when the
// target has no path.
func HTTPProbe(ctx context.Context, t ProbeTarget) error {
	timeout := t.Timeout
	if timeout == 0 {
		timeout = probeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if t.Path == "" {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp", t.Address)
		if err != nil {
			return err
		}
		return conn.Close()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+t.Address+t.Path, nil)
	if err == nil {
		tracing.Unrecorded(req)
	}
	if err != nil {
		return err
	}
	if t.Host != "" {
		req.Host = t.Host
	}
	req.Header.Set("User-Agent", "slipway-health-check")
	client := &http.Client{
		// A redirect is an answer; following it could leave the container.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 || (t.Strict && resp.StatusCode >= 400) {
		return &badAnswer{path: t.Path, status: resp.Status}
	}
	return nil
}

// waitHealthy probes a new container until it passes its health check, it
// stops running, or the timeout runs out.
//
// With patient, for a first deploy that has no old container to fall back
// to, the container may exit and be restarted by Docker until the timeout:
// an app often starts before a database it needs takes connections. It
// passes once it runs, and answers, after its last restart.
func (w *Workloads) waitHealthy(ctx context.Context, spec workload.Spec, id string, r route, patient bool) error {
	check, err := probeFor(spec, r)
	if err != nil {
		return err
	}
	timeout := time.Duration(spec.HealthTimeout()) * time.Second
	started := time.Now()
	deadline := started.Add(timeout)
	upSince, restarts := started, 0
	var last error
	for {
		d, err := w.Runtime.InspectContainer(ctx, id)
		if err != nil {
			return fmt.Errorf("inspect new container: %w", err)
		}
		crash := crashed(d)
		if crash != nil && patient && d.State.Running && !d.State.Restarting {
			crash = nil // restarted, and running again
			if d.RestartCount != restarts {
				upSince, restarts = time.Now(), d.RestartCount
			}
		}
		switch {
		case crash != nil && (!patient || !time.Now().Before(deadline)):
			return w.Watch.explain(crash, d, spec.MemoryBytes)
		case crash != nil:
			last = crash // Docker restarts it
		case check.none:
			if time.Since(upSince) >= w.minUptime() {
				return nil
			}
		default:
			network, _ := w.network(spec.Name)
			ip := d.IP(network)
			if ip == "" {
				last = errors.New("the container has no address yet")
			} else {
				last = w.probe()(ctx, ProbeTarget{
					Address: net.JoinHostPort(ip, strconv.Itoa(check.port)),
					Path:    check.path,
					Host:    check.host,
					Strict:  check.strict,
				})
				if last == nil {
					return nil
				}
			}
		}
		if !time.Now().Before(deadline) {
			if last == nil {
				last = errors.New("no answer")
			}
			return fmt.Errorf("health check (%s) did not pass within %s: %v", check, timeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(w.probeInterval()):
		}
	}
}

// crashed reports a container that has exited or is being restarted after
// exiting.
func crashed(d docker.ContainerDetails) error {
	if d.State.Running && !d.State.Restarting && d.RestartCount == 0 {
		return nil
	}
	if d.State.Running && d.State.ExitCode == 0 {
		// Docker restarted it already; the exit code of the crash is gone.
		return fmt.Errorf("the container exited and Docker restarted it (%d restart(s))", max(d.RestartCount, 1))
	}
	msg := fmt.Sprintf("the container exited with code %d", d.State.ExitCode)
	if d.State.Error != "" {
		msg += ": " + d.State.Error
	}
	return errors.New(msg)
}

func (w *Workloads) probe() func(context.Context, ProbeTarget) error {
	if w.Probe != nil {
		return w.Probe
	}
	return HTTPProbe
}

func (w *Workloads) probeInterval() time.Duration {
	if w.ProbeInterval > 0 {
		return w.ProbeInterval
	}
	return DefaultProbeInterval
}

func (w *Workloads) minUptime() time.Duration {
	if w.MinUptime > 0 {
		return w.MinUptime
	}
	return DefaultMinUptime
}

// rollout replaces a workload's containers with one running spec, which
// must pass its health check first. The new container starts next to the old
// one, unless the spec stops the old one first: then that starts again if the
// new one fails.
func (w *Workloads) rollout(ctx context.Context, spec workload.Spec, hash string, r route, old []docker.Container) (string, error) {
	if err := spec.MissingFile(); err != nil {
		return "", err
	}
	image := workload.NormalizeImage(spec.Image)
	if err := w.ensureImage(ctx, spec.Name, image); err != nil {
		if workload.IsBuiltImage(image) {
			return "", err
		}
		return "", fmt.Errorf("pull %s: %w", image, err)
	}

	// A first deploy, with nothing serving, may wait out restarts.
	patient := !slices.ContainsFunc(old, docker.Container.Running)
	var stopped []docker.Container
	stopFirst := spec.StopsFirst()
	if stopFirst {
		old = slices.Clone(old)
		for i, c := range old {
			if !c.Running() {
				continue
			}
			if err := w.Runtime.StopContainer(ctx, c.ID, w.StopTimeout); err != nil {
				w.restart(ctx, spec.Name, stopped)
				return "", fmt.Errorf("stop old container: %w", err)
			}
			stopped = append(stopped, c)
			old[i].State = "exited"
		}
	}
	fail := func(id string, err error) (string, error) {
		if id != "" {
			w.capture(ctx, spec.Name, id)
			if w.BeforeRemove != nil {
				w.BeforeRemove(ctx, docker.Container{ID: id, Created: time.Now().Unix(),
					Labels: map[string]string{LabelWorkload: spec.Name}})
			}
			if rmErr := w.Runtime.RemoveContainer(ctx, id); rmErr != nil {
				w.Log.Warn("remove failed container", "workload", spec.Name, "container", short(id), "err", rmErr)
			}
		}
		w.restart(ctx, spec.Name, stopped)
		return "", err
	}

	name := containerName(spec.Name, hash, w.netKey(spec.Name))
	cfg := w.containerConfig(spec, image, hash)
	cmd, err := w.CommandFor(ctx, cfg, cfg.Cmd)
	if err != nil {
		return fail("", err)
	}
	cfg.Cmd = cmd
	w.addTrace(ctx, spec, image, &cfg)
	id, err := w.Runtime.CreateContainer(ctx, name, cfg)
	if err != nil {
		return fail("", err)
	}
	if err := w.Runtime.StartContainer(ctx, id); err != nil {
		return fail(id, fmt.Errorf("start: %w", err))
	}
	w.Log.Info("workload starting", "workload", spec.Name, "container", short(id), "image", image, "stop_first", stopFirst)
	if err := w.waitHealthy(ctx, spec, id, r, patient); err != nil {
		return fail(id, err)
	}

	// Move traffic before the old container goes away.
	w.setServing(spec.Name, name)
	if w.OnSwitch != nil {
		if err := w.OnSwitch(ctx); err != nil {
			w.Log.Warn("moving traffic to the new container", "workload", spec.Name, "err", err)
		}
	}
	if err := w.removeAll(ctx, old); err != nil {
		return id, err
	}
	w.Log.Info("workload started", "workload", spec.Name, "container", short(id), "image", image)
	return id, nil
}

// capture keeps the end of a failed container's output, which goes away
// with the container.
func (w *Workloads) capture(ctx context.Context, name, id string) {
	r, ok := w.Runtime.(LogReader)
	if !ok {
		return
	}
	logs, err := r.Logs(ctx, id, docker.LogOptions{Tail: FailedLogLines})
	if err != nil {
		w.Log.Warn("read the failed container's logs", "workload", name, "container", short(id), "err", err)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.captured == nil {
		w.captured = map[string]string{}
	}
	w.captured[name] = logs
}

// restart starts containers that a stop-first rollout stopped, after the
// new one failed.
func (w *Workloads) restart(ctx context.Context, workloadName string, stopped []docker.Container) {
	for _, c := range stopped {
		if err := w.Runtime.StartContainer(ctx, c.ID); err != nil {
			w.Log.Warn("restart previous container", "workload", workloadName, "container", short(c.ID), "err", err)
			continue
		}
		w.Log.Info("previous container restarted", "workload", workloadName, "container", short(c.ID))
	}
}

func containerName(workloadName, hash, net string) string {
	name := "slipway-" + workloadName + "-" + hash[:8]
	if net != "" {
		sum := sha256.Sum256([]byte(net))
		name += "-" + hex.EncodeToString(sum[:2])
	}
	return name
}
