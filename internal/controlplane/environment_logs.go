package controlplane

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// The logs and metrics of everything in an environment together, for the
// project's Logs and Metrics pages. See docs/adr/0062-project-observability.md.

const (
	// maxEnvServices is the most services one request asks about.
	maxEnvServices = 40
	// envLogsAtOnce and envSearchesAtOnce are how many of them it asks at a
	// time: a search reads files, the end of the output does not.
	envLogsAtOnce     = 10
	envSearchesAtOnce = 4
	// maxEnvLines is the most lines one answer has.
	maxEnvLines = 2000
)

// ServiceProblem is a service that could not be asked, and why.
type ServiceProblem struct {
	Service string `json:"service"`
	Error   string `json:"error"`
}

// EnvLogLine is a line of a service's output. Time is as the container's
// server stamped it.
type EnvLogLine struct {
	Service string `json:"service"`
	Time    string `json:"time,omitempty"`
	Line    string `json:"line"`
}

// EnvLogs is the end of the output of an environment's services, oldest
// line first.
type EnvLogs struct {
	Lines []EnvLogLine `json:"lines"`
	// After has each service's newest line: sent back, it gets what came
	// since. One time for all would lose lines: servers' clocks differ, and
	// they are not asked at the same instant.
	After       map[string]string `json:"after"`
	Unavailable []ServiceProblem  `json:"unavailable,omitempty"`
}

// EnvLogQuery chooses the output EnvironmentLogs returns.
type EnvLogQuery struct {
	Services []string // empty: all of them
	Lines    int      // of each service; 0 means 100
	Search   string
	After    map[string]string
}

// envServices returns an environment's services, or those of names.
func (cp *ControlPlane) envServices(ctx context.Context, project, env string, names []string) ([]state.Service, error) {
	if env == "" {
		env = state.DefaultEnvironment
	}
	list, err := cp.store.ListServices(ctx, project, env)
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		list = slices.DeleteFunc(list, func(s state.Service) bool { return !slices.Contains(names, s.Name) })
	}
	if len(list) > maxEnvServices {
		return nil, &invalidArgError{fmt.Errorf("%s has %d services: choose at most %d", env, len(list), maxEnvServices)}
	}
	return list, nil
}

// each runs f for every service, some at a time.
func each(list []state.Service, atOnce int, f func(i int, s state.Service)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, atOnce)
	for i, s := range list {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(i, s)
		})
	}
	wg.Wait()
}

// EnvironmentLogs returns the end of the output of an environment's
// services.
func (cp *ControlPlane) EnvironmentLogs(ctx context.Context, project, env string, q EnvLogQuery) (EnvLogs, error) {
	list, err := cp.envServices(ctx, project, env, q.Services)
	if err != nil {
		return EnvLogs{}, err
	}
	list = slices.DeleteFunc(list, func(s state.Service) bool { return s.NodeID == "" })
	since := make([]time.Time, len(list))
	for i, s := range list {
		if v := q.After[s.Name]; v != "" {
			if since[i], err = time.Parse(time.RFC3339Nano, v); err != nil {
				return EnvLogs{}, &invalidArgError{fmt.Errorf("after has no time for %s", s.Name)}
			}
		}
	}
	lines := q.Lines
	if lines <= 0 {
		lines = 100
	}
	answers := make([]WorkloadLogs, len(list))
	errs := make([]error, len(list))
	asked := cp.now()
	each(list, envLogsAtOnce, func(i int, s state.Service) {
		answers[i], errs[i] = cp.ServiceLogs(ctx, project, env, s.Name, LogQuery{Lines: lines, Since: since[i], Search: q.Search})
	})

	type stamped struct {
		EnvLogLine
		at time.Time
	}
	var all []stamped
	out := EnvLogs{Lines: []EnvLogLine{}, After: map[string]string{}}
	for i, s := range list {
		if v := q.After[s.Name]; v != "" {
			out.After[s.Name] = v
		}
		if errs[i] != nil {
			if ctx.Err() != nil {
				return EnvLogs{}, ctx.Err()
			}
			out.Unavailable = append(out.Unavailable, ServiceProblem{Service: s.Name, Error: errs[i].Error()})
			continue
		}
		at := since[i]
		for l := range strings.Lines(answers[i].Logs) {
			l = strings.TrimRight(l, "\r\n")
			stamp, text, ok := strings.Cut(l, " ")
			t, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				// A line without a time, such as a note, goes with the one before.
				stamp, text = "", l
			} else {
				at = t
				if !ok {
					text = ""
				}
				out.After[s.Name] = stamp
			}
			all = append(all, stamped{EnvLogLine{Service: s.Name, Time: stamp, Line: text}, at})
		}
		// A search that found nothing goes on from now, not from the start
		// again.
		if q.Search != "" && out.After[s.Name] == "" {
			out.After[s.Name] = asked.Add(-5 * time.Second).UTC().Format(time.RFC3339Nano)
		}
	}
	slices.SortStableFunc(all, func(a, b stamped) int { return a.at.Compare(b.at) })
	if len(all) > maxEnvLines {
		all = all[len(all)-maxEnvLines:]
	}
	for _, l := range all {
		out.Lines = append(out.Lines, l.EnvLogLine)
	}
	return out, nil
}

// SearchEnvironmentLogs searches the stored lines of an environment's
// services.
func (cp *ControlPlane) SearchEnvironmentLogs(ctx context.Context, project, env string, services []string, q LogSearchQuery) (LogSearch, error) {
	list, err := cp.envServices(ctx, project, env, services)
	if err != nil {
		return LogSearch{}, err
	}
	found := make([]LogSearch, len(list))
	errs := make([]error, len(list))
	each(list, envSearchesAtOnce, func(i int, s state.Service) {
		found[i], errs[i] = cp.SearchLogs(ctx, project, env, s.Name, q)
	})
	for _, err := range errs {
		if err != nil {
			return LogSearch{}, err
		}
	}
	return joinSearches(list, found, q.Limit), nil
}

// joinSearches puts the services' lines in one order. Where one was looked
// back no further than a time, the others' older lines wait for the next
// page, so that there are no holes.
func joinSearches(list []state.Service, found []LogSearch, limit int) LogSearch {
	out := LogSearch{Entries: []LogLine{}}
	var from time.Time
	for _, f := range found {
		if f.MoreBefore != nil && f.MoreBefore.After(from) {
			from = *f.MoreBefore
		}
	}
	add := func(to *[]DrainTest, more []DrainTest) {
		for _, p := range more {
			if !slices.ContainsFunc(*to, func(q DrainTest) bool { return q.Server == p.Server }) {
				*to = append(*to, p)
			}
		}
	}
	for i, f := range found {
		add(&out.Unavailable, f.Unavailable)
		add(&out.Damaged, f.Damaged)
		for _, e := range f.Entries {
			if e.Time.Before(from) {
				continue
			}
			e.Service = list[i].Name
			out.Entries = append(out.Entries, e)
		}
	}
	slices.SortStableFunc(out.Entries, func(a, b LogLine) int { return a.Time.Compare(b.Time) })
	if limit <= 0 {
		limit = 200
	}
	if len(out.Entries) > limit {
		out.Entries = out.Entries[len(out.Entries)-limit:]
		from = out.Entries[0].Time
	}
	if !from.IsZero() {
		out.MoreBefore = &from
	}
	return out
}

// ServiceSeries is a service's use of its server over a range: one value of
// each kind for every time in At.
type ServiceSeries struct {
	Service string    `json:"service"`
	At      []int64   `json:"at"` // Unix seconds
	CPU     []float64 `json:"cpu"`
	Memory  []int64   `json:"memory"`
	NetRx   []int64   `json:"net_rx"`
	NetTx   []int64   `json:"net_tx"`
}

// EnvMetrics is what an environment's services used, hungriest first.
type EnvMetrics struct {
	Range    string          `json:"range"`
	Step     int             `json:"step_seconds"`
	Services []ServiceSeries `json:"services"`
}

// EnvironmentMetrics returns the resource use of an environment's services
// over a range.
func (cp *ControlPlane) EnvironmentMetrics(ctx context.Context, project, env, rng string) (EnvMetrics, error) {
	r, err := metricsRange(rng)
	if err != nil {
		return EnvMetrics{}, err
	}
	list, err := cp.envServices(ctx, project, env, nil)
	if err != nil {
		return EnvMetrics{}, err
	}
	out := EnvMetrics{Range: r.Name, Step: int(r.Step.Seconds()), Services: make([]ServiceSeries, len(list))}
	errs := make([]error, len(list))
	each(list, 4, func(i int, svc state.Service) {
		pts, err := cp.store.WorkloadMetrics(ctx, workloadsOf(svc), cp.now().Add(-r.Span), r.Step)
		errs[i] = err
		s := ServiceSeries{Service: svc.Name, At: []int64{}, CPU: []float64{}, Memory: []int64{}, NetRx: []int64{}, NetTx: []int64{}}
		for _, p := range pts {
			s.At = append(s.At, p.At.Unix())
			s.CPU = append(s.CPU, math.Round(p.CPU*100)/100)
			s.Memory = append(s.Memory, p.MemoryUsed)
			s.NetRx = append(s.NetRx, p.NetRx)
			s.NetTx = append(s.NetTx, p.NetTx)
		}
		out.Services[i] = s
	})
	for _, err := range errs {
		if err != nil {
			return EnvMetrics{}, err
		}
	}
	last := func(s ServiceSeries) int64 {
		if len(s.Memory) == 0 {
			return -1
		}
		return s.Memory[len(s.Memory)-1]
	}
	slices.SortStableFunc(out.Services, func(a, b ServiceSeries) int { return cmp.Compare(last(b), last(a)) })
	return out, nil
}

// workloadsOf names the containers a service runs as.
func workloadsOf(svc state.Service) []string {
	var names []string
	for _, p := range svc.Placements() {
		names = append(names, svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName())
	}
	return names
}
