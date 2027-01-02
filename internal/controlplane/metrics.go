package controlplane

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/traffic"
)

// Metrics: see docs/adr/0014-observability.md.

// ReportMetrics stores a node's samples. Workloads the node did not last
// report running are left out, so a node cannot write another's metrics.
func (s *agentService) ReportMetrics(ctx context.Context, req *agentv1.ReportMetricsRequest) (*agentv1.ReportMetricsResponse, error) {
	const maxSamples, maxWorkloads, maxLinks = 120, 1000, 20000
	if len(req.GetSamples()) > maxSamples {
		return nil, status.Error(codes.InvalidArgument, "too many samples")
	}
	nodeID := nodeIDFrom(ctx)
	mine := s.cp.reports.workloads(nodeID)
	now := s.cp.now()
	if req.GetSentAt() != nil {
		ahead, changed := s.cp.troubles.readClock(nodeID, req.GetSentAt().AsTime(), now)
		if changed {
			s.cp.emitNode(EventNode, nodeID)
		}
		// Samples go by dokd's clock, or those of a server whose own is off
		// would be dropped below.
		for _, sm := range req.GetSamples() {
			sm.Time -= int64(ahead / time.Second)
		}
	}
	var nodes []state.NodeSample
	var works []state.WorkloadSample
	var requests []state.TrafficSample
	var between []state.LinkSample
	workloadAt := s.cp.reports.workloadAt()
	for _, sm := range req.GetSamples() {
		at := time.Unix(sm.GetTime(), 0).UTC().Truncate(time.Minute)
		// A node's clock may be off a little; samples far from now are not
		// kept.
		if at.Before(now.Add(-2*time.Hour)) || at.After(now.Add(5*time.Minute)) {
			continue
		}
		if len(sm.GetWorkloads()) > maxWorkloads || len(sm.GetTraffic()) > maxWorkloads || len(sm.GetLinks()) > maxLinks {
			return nil, status.Error(codes.InvalidArgument, "too many workloads in a sample")
		}
		if n := sm.GetNode(); n != nil {
			nodes = append(nodes, state.NodeSample{
				At: at, CPU: percent(n.GetCpuPercent(), 100), CPUs: int(min(n.GetCpus(), 4096)),
				MemoryUsed: size(n.GetMemoryUsed()), MemoryTotal: size(n.GetMemoryTotal()),
				DiskUsed: size(n.GetDiskUsed()), DiskTotal: size(n.GetDiskTotal()),
				NetRx: size(n.GetNetRx()), NetTx: size(n.GetNetTx()),
			})
		}
		for _, w := range sm.GetWorkloads() {
			name := clean(w.GetName())
			if _, ok := mine[name]; !ok {
				continue
			}
			works = append(works, state.WorkloadSample{
				Workload: name, At: at, CPU: percent(w.GetCpuPercent(), 100*4096),
				MemoryUsed: size(w.GetMemoryUsed()), MemoryLimit: size(w.GetMemoryLimit()),
				NetRx: size(w.GetNetRx()), NetTx: size(w.GetNetTx()), Restarts: int(min(w.GetRestarts(), math.MaxInt32)),
			})
		}
		for _, t := range sm.GetTraffic() {
			name := clean(t.GetName())
			if _, ok := mine[name]; ok {
				requests = append(requests, state.TrafficSample{Workload: name, At: at, Counts: traffic.FromProto(t.GetCounts())})
			}
		}
		between = append(between, s.cp.linkSamples(sm, at, mine, workloadAt)...)
	}
	for _, sm := range req.GetSamples() {
		s.cp.links.set(nodeID, sm)
	}
	// All leave out what is stored already, so a node that is told to send
	// them again adds nothing twice.
	if err := errors.Join(s.cp.store.SaveMetrics(ctx, nodeID, nodes, works), s.cp.store.SaveTraffic(ctx, nodeID, requests),
		s.cp.store.SaveLinks(ctx, nodeID, between)); err != nil {
		s.cp.log.Warn("save metrics", "node_id", nodeID, "err", err)
		return nil, status.Error(codes.Unavailable, "could not save metrics; send them again")
	}
	return &agentv1.ReportMetricsResponse{}, nil
}

// percent keeps a reported percentage within [0, top].
func percent(v, top float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	return math.Min(v, top)
}

// size keeps a reported byte count within what Postgres stores.
func size(v uint64) int64 { return int64(min(v, math.MaxInt64)) }

// MetricsRange is how far back a chart looks, and the step of its points.
type MetricsRange struct {
	Name string
	Span time.Duration
	Step time.Duration
}

// MetricsRanges are the ranges charts offer: each has 300 to 360 points.
var MetricsRanges = []MetricsRange{
	{"1h", time.Hour, time.Minute},
	{"6h", 6 * time.Hour, time.Minute},
	{"24h", 24 * time.Hour, 5 * time.Minute},
	{"7d", 7 * 24 * time.Hour, 30 * time.Minute},
	{"30d", 30 * 24 * time.Hour, 2 * time.Hour},
}

func metricsRange(name string) (MetricsRange, error) {
	if name == "" {
		return MetricsRanges[0], nil
	}
	for _, r := range MetricsRanges {
		if r.Name == name {
			return r, nil
		}
	}
	return MetricsRange{}, &invalidArgError{fmt.Errorf("range is one of 1h, 6h, 24h, 7d and 30d, not %q", name)}
}

// Metrics is a chart's data.
type Metrics struct {
	Range  string              `json:"range"`
	Step   int                 `json:"step_seconds"`
	Points []state.MetricPoint `json:"points"`
}

// ServiceMetrics returns a service's resource use over a range.
func (cp *ControlPlane) ServiceMetrics(ctx context.Context, project, env, name, rng string) (Metrics, error) {
	r, err := metricsRange(rng)
	if err != nil {
		return Metrics{}, err
	}
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return Metrics{}, err
	}
	pts, err := cp.store.WorkloadMetrics(ctx, workloadsOf(svc), cp.now().Add(-r.Span), r.Step)
	if err != nil {
		return Metrics{}, err
	}
	return Metrics{Range: r.Name, Step: int(r.Step.Seconds()), Points: pts}, nil
}

// NodeMetrics returns a node's resource use over a range.
func (cp *ControlPlane) NodeMetrics(ctx context.Context, nodeID, rng string) (Metrics, error) {
	r, err := metricsRange(rng)
	if err != nil {
		return Metrics{}, err
	}
	if _, err := cp.store.GetNode(ctx, nodeID); err != nil {
		return Metrics{}, err
	}
	pts, err := cp.store.NodeMetrics(ctx, nodeID, cp.now().Add(-r.Span), r.Step)
	if err != nil {
		return Metrics{}, err
	}
	return Metrics{Range: r.Name, Step: int(r.Step.Seconds()), Points: pts}, nil
}

// pruneObservations deletes metrics past their retention, alerts resolved
// more than 30 days ago and audit entries past the audit retention.
func pruneErr(_ int64, err error) error { return err }

func (cp *ControlPlane) pruneObservations(ctx context.Context) error {
	now := cp.now()
	_, auditErr := cp.store.PruneAudit(ctx, now)
	gone, historyErr := cp.store.PruneHistory(ctx, now)
	if len(gone) > 0 {
		cp.log.Info("old history removed", "removed", gone)
	}
	return errors.Join(
		cp.store.PruneMetrics(ctx, now.Add(-state.MetricsRetention), now.Add(-state.MetricsMinutes)),
		cp.store.PruneAlerts(ctx, now.Add(-30*24*time.Hour)),
		pruneErr(cp.store.PruneCronRuns(ctx, now.Add(-CronRetention))),
		cp.store.PruneDeployedImages(ctx, now),
		cp.store.PruneUptime(ctx, now),
		cp.prunePITR(ctx),
		auditErr,
		historyErr,
	)
}
