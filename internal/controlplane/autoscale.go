package controlplane

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// Automatic scaling: services whose number of replicas follows how busy they
// are. See docs/adr/0086-automatic-scaling.md.

const (
	// scaleUpMinutes in a row must ask for more replicas.
	scaleUpMinutes = 2
	// scaleDownMinutes must all do with fewer, and most of them, and the
	// last, must be measured in full.
	scaleDownMinutes  = 10
	scaleDownMeasured = 8
	// scaleDownRoom is how much of what is aimed for the replicas that stay
	// may be given, so that one that goes is not needed right away.
	scaleDownRoom = 0.9
	// flatOut is the share of its CPU limit from which nobody knows how much
	// more a replica would use.
	flatOut = 0.95
	// metricsLate is how long after a minute its samples may arrive.
	metricsLate = 20 * time.Second
	// drainTime is how long a replica runs on without new visitors: every
	// server has long heard to send it none.
	drainTime = 30 * time.Second
)

// AutoscaleStatus is what automatic scaling makes of a service now.
type AutoscaleStatus struct {
	// Replicas is how many get visitors, and Wanted how many it would run
	// were it allowed more and had the servers room for all.
	Replicas int `json:"replicas"`
	Wanted   int `json:"wanted"`
	// CPUPercent and RequestsPerMinute are each replica's share in the last
	// minute measured; not set before one was, or if it is not aimed for.
	CPUPercent        *float64   `json:"cpu_percent,omitempty"`
	RequestsPerMinute *float64   `json:"requests_per_minute,omitempty"`
	MeasuredAt        *time.Time `json:"measured_at,omitempty"`
	// Note says what keeps it from what it wants, in a sentence.
	Note string `json:"note,omitempty"`
}

type autoscaler struct {
	mu     sync.Mutex
	status map[string]AutoscaleStatus // by service id
}

func (a *autoscaler) get(id string) *AutoscaleStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, ok := a.status[id]
	if !ok {
		return nil
	}
	return &st
}

func (a *autoscaler) set(id string, st AutoscaleStatus) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		a.status = map[string]AutoscaleStatus{}
	}
	a.status[id] = st
}

// SetAutoscale has a service's number of replicas follow how busy it is, or,
// with nil, stay as it is now.
func (cp *ControlPlane) SetAutoscale(ctx context.Context, project, env, name string, a *state.Autoscale) (ServiceView, error) {
	offline, err := cp.offlineNodes(ctx)
	if err != nil {
		return ServiceView{}, err
	}
	svc, change, err := cp.store.SetAutoscale(ctx, project, env, name, a, offline, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	if a := svc.Autoscale; a != nil {
		cp.log.Info("automatic scaling set", "service", svc.Label(), "min", a.Min, "max", a.Max, "cpu_percent", a.CPUPercent,
			"requests_per_minute", a.RequestsPerMinute, "replicas", svc.Serving())
	} else {
		cp.log.Info("automatic scaling turned off", "service", svc.Label(), "replicas", svc.Serving())
	}
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

func (cp *ControlPlane) offlineNodes(ctx context.Context) ([]string, error) {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range nodes {
		if !cp.connected(n.ID) {
			out = append(out, n.ID)
		}
	}
	return out, nil
}

// sweepAutoscale removes the replicas that got no more visitors for
// drainTime, and has the services that scale automatically run as many as
// they need now.
func (cp *ControlPlane) sweepAutoscale(ctx context.Context) {
	now := cp.now()
	gone, change, err := cp.store.FinishDrains(ctx, now.Add(-drainTime))
	if err != nil {
		cp.log.Warn("automatic scaling: remove replicas", "err", err)
	}
	if len(gone) > 0 {
		cp.notify(change)
		for _, svc := range gone {
			cp.emit(EventService, svc.Project, svc.Environment, svc.Name)
		}
	}
	services, err := cp.store.Autoscaled(ctx)
	if err != nil {
		cp.log.Warn("automatic scaling: list services", "err", err)
		return
	}
	cp.scaler.mu.Lock()
	for id := range cp.scaler.status {
		if !slices.ContainsFunc(services, func(s state.Service) bool { return s.ID == id }) {
			delete(cp.scaler.status, id)
		}
	}
	cp.scaler.mu.Unlock()
	if len(services) == 0 {
		return
	}
	logs, err := cp.store.LogSettings(ctx)
	if err != nil {
		cp.log.Warn("automatic scaling: read the log settings", "err", err)
		return
	}
	offline, err := cp.offlineNodes(ctx)
	if err != nil {
		cp.log.Warn("automatic scaling: list servers", "err", err)
		return
	}
	for _, svc := range services {
		if err := cp.autoscale(ctx, svc, logs.HTTPLogs, offline, now); err != nil && ctx.Err() == nil {
			cp.log.Warn("automatic scaling", "service", svc.Label(), "err", err)
		}
	}
}

// autoscale looks at one service, and scales it if it must.
func (cp *ControlPlane) autoscale(ctx context.Context, svc state.Service, counted bool, offline []string, now time.Time) error {
	load, err := cp.store.ServiceLoad(ctx, svc, now.Add(-(scaleDownMinutes+2)*time.Minute))
	if err != nil {
		return err
	}
	d := decide(svc, load.Minutes, counted, now)
	serving := svc.Serving()
	switch {
	case svc.Spec.Image == "" || svc.NodeID == "":
		d.to, d.Note = serving, "It does not run yet."
	case svc.Deploy.Status == state.DeployPending:
		d.to, d.Note = serving, "It waits for the deploy to end."
	}
	if d.to != serving {
		scaled, change, err := cp.store.ScaleTo(ctx, svc.ID, d.to, d.why, offline, now)
		if err != nil {
			d.Note = "It could not change its number of replicas: " + err.Error() + "."
			cp.scaler.set(svc.ID, d.AutoscaleStatus)
			return err
		}
		if is := scaled.Serving(); is != serving {
			cp.changed(scaled, change)
			cp.log.Info("service scaled automatically", "service", scaled.Label(), "from", serving, "to", is, "why", d.why)
			cp.auditSystem(ctx, "service.autoscale", scaled.Project, scaled.Environment, scaled.Name,
				map[string]any{"from": serving, "to": is, "why": d.why})
			d.Replicas = is
		}
		if d.to > d.Replicas {
			d.Note = fmt.Sprintf("It wants %d replicas, but your servers have room for only %d. Add a server to run more.", d.to, d.Replicas)
		}
	}
	cp.scaler.set(svc.ID, d.AutoscaleStatus)
	return nil
}

// decision is how many replicas a service should run, and why.
type decision struct {
	AutoscaleStatus
	to  int
	why string
}

// decide works out how many replicas a service should run from what they did
// each minute since they last changed. counted is false when requests are
// not counted.
//
// The load is what all of them did together, never an estimate for one that
// was not measured: a replica that is only starting does nothing yet, and
// counting it as busy as the others would ask for more and more.
func decide(svc state.Service, minutes []state.LoadMinute, counted bool, now time.Time) decision {
	a, serving := *svc.Autoscale, svc.Serving()
	d := decision{AutoscaleStatus: AutoscaleStatus{Replicas: serving, Wanted: serving}, to: serving}
	limit := 100.0 // percent of a core
	if svc.Spec.CPUMillis > 0 {
		limit = float64(svc.Spec.CPUMillis) / 10
	}
	// need is how many replicas a minute's load needs, each given room of
	// what is aimed for.
	need := func(m state.LoadMinute, room float64) int {
		n := 1.0
		if a.CPUPercent > 0 {
			n = max(n, m.CPU/(limit*float64(a.CPUPercent)/100*room))
		}
		if a.RequestsPerMinute > 0 && counted {
			n = max(n, float64(m.Requests)/(float64(a.RequestsPerMinute)*room))
		}
		return int(math.Ceil(n - 1e-9))
	}
	last := now.Add(-metricsLate).Truncate(time.Minute).Add(-time.Minute)
	at := func(back int) (state.LoadMinute, bool) {
		t := last.Add(-time.Duration(back) * time.Minute)
		i := slices.IndexFunc(minutes, func(m state.LoadMinute) bool { return m.At.Equal(t) })
		if i < 0 {
			return state.LoadMinute{}, false
		}
		return minutes[i], true
	}

	blind := a.RequestsPerMinute > 0 && !counted
	newest, ok := at(0)
	if !ok {
		d.Note = "Not measured since it last changed. Its servers send what it uses once a minute."
		return d
	}
	each := float64(max(newest.Replicas, 1))
	cpu, requests := newest.CPU/each/limit*100, float64(newest.Requests)/float64(serving)
	d.MeasuredAt = &newest.At
	if a.CPUPercent > 0 {
		d.CPUPercent = &cpu
	}
	if a.RequestsPerMinute > 0 && counted {
		d.RequestsPerMinute = &requests
	}

	up, full := math.MaxInt, svc.Spec.CPUMillis > 0 && a.CPUPercent > 0
	for i := range scaleUpMinutes {
		m, ok := at(i)
		if !ok {
			up = 0
			break
		}
		up = min(up, need(m, 1))
		full = full && m.Replicas >= serving && m.CPU >= flatOut*limit*float64(m.Replicas)
	}
	if up > serving {
		if full {
			// They use all they may, so the load may be anything.
			up = max(up, 2*serving)
		}
		d.Wanted, d.to = up, a.Clamp(up)
	}
	if d.to <= serving && !blind {
		down, measured := 0, 0
		for i := range scaleDownMinutes {
			if m, ok := at(i); ok && m.Replicas >= serving {
				down, measured = max(down, need(m, scaleDownRoom)), measured+1
			} else if i == 0 {
				break
			}
		}
		if measured >= scaleDownMeasured && down < serving {
			d.to = a.Clamp(down)
			d.Wanted = d.to
		}
	}

	switch {
	case d.Wanted > a.Max:
		d.Note = fmt.Sprintf("It wants %d replicas, and may have %d.", d.Wanted, a.Max)
	case blind:
		d.Note = "Requests are not counted while request logs are off, so it only adds replicas, by CPU. Turn them on in Settings, under Logs."
		if a.CPUPercent == 0 {
			d.Note = "Requests are not counted while request logs are off, so it does not scale. Turn them on in Settings, under Logs."
		}
	case a.CPUPercent == 0 && len(svc.Domains) == 0 && len(svc.PathOf) == 0:
		d.Note = "It has no domain, so DokForge sees no requests to it."
	}
	var did string
	byRequests := a.RequestsPerMinute > 0 && counted &&
		(a.CPUPercent == 0 || requests/float64(a.RequestsPerMinute) >= cpu/float64(a.CPUPercent))
	if byRequests {
		did = strconv.FormatFloat(math.Round(requests), 'f', 0, 64) + " requests a minute each"
	} else {
		did = strconv.FormatFloat(math.Round(cpu), 'f', 0, 64) + "% CPU each"
	}
	if d.to > serving {
		d.why = "busy: " + did
	} else {
		d.why = "quiet: " + did
	}
	return d
}

// drainRoutes keeps a node's proxy from sending visitors to replicas that are
// about to go. Those on other nodes are left out where their addresses are
// looked up.
func drainRoutes(doc *agentv1.DesiredState, services []state.Service) {
	leaving := map[string]string{} // workload -> the first replica's
	for _, svc := range services {
		if svc.Leaving(max(svc.Replica, 1)) {
			leaving[svc.WorkloadName()] = svc.AsReplica(1, "").WorkloadName()
		}
	}
	if len(leaving) == 0 {
		return
	}
	is := func(name string) bool { _, ok := leaving[name]; return ok }
	drain := func(r *agentv1.Route) {
		r.LocalWorkloads = slices.DeleteFunc(r.LocalWorkloads, is)
		first, ok := leaving[r.GetWorkload()]
		if !ok {
			return
		}
		// Another replica here, or else the first by name, which this node
		// does not run: the remote ones answer.
		r.Workload = first
		if len(r.LocalWorkloads) > 0 {
			r.Workload, r.LocalWorkloads = r.LocalWorkloads[0], r.LocalWorkloads[1:]
		}
	}
	for _, r := range doc.Routes {
		drain(r)
		for _, p := range r.GetPaths() {
			if p.GetRoute() != nil {
				drain(p.GetRoute())
			}
		}
	}
}
