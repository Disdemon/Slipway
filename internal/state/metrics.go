package state

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// MetricsRetention is how long metrics are kept.
const MetricsRetention = 7 * 24 * time.Hour

// NodeSample is a node's resource use over one minute.
type NodeSample struct {
	At          time.Time
	CPU         float64 // of all cores: 100 is every core busy
	CPUs        int
	MemoryUsed  int64
	MemoryTotal int64
	DiskUsed    int64
	DiskTotal   int64
	NetRx       int64 // bytes a second
	NetTx       int64
}

// WorkloadSample is a workload's resource use over one minute.
type WorkloadSample struct {
	Workload string
	// NodeID is where it ran; only RecentWorkloadSamples fills it in.
	NodeID      string
	At          time.Time
	CPU         float64 // of one core
	MemoryUsed  int64
	MemoryLimit int64 // 0: none
	NetRx       int64
	NetTx       int64
	Restarts    int
}

// MetricPoint is one point of a chart: the average over its step, except
// totals, limits and restarts, which are the largest seen.
type MetricPoint struct {
	At          time.Time `json:"at"`
	CPU         float64   `json:"cpu"`
	MemoryUsed  int64     `json:"memory_used"`
	MemoryTotal int64     `json:"memory_total,omitempty"`
	DiskUsed    int64     `json:"disk_used,omitempty"`
	DiskTotal   int64     `json:"disk_total,omitempty"`
	NetRx       int64     `json:"net_rx"`
	NetTx       int64     `json:"net_tx"`
	Restarts    int       `json:"restarts,omitempty"`
}

// SaveMetrics implements Store. A minute already stored is left as it is,
// so a node may send a sample again.
func (s *PostgresStore) SaveMetrics(ctx context.Context, nodeID string, nodes []NodeSample, workloads []WorkloadSample) error {
	b := &pgx.Batch{}
	for _, n := range nodes {
		b.Queue(`INSERT INTO node_metrics (node_id, at, cpu, cpus, memory_used, memory_total, disk_used, disk_total, net_rx, net_tx)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT DO NOTHING`,
			nodeID, n.At, n.CPU, n.CPUs, n.MemoryUsed, n.MemoryTotal, n.DiskUsed, n.DiskTotal, n.NetRx, n.NetTx)
	}
	for _, w := range workloads {
		b.Queue(`INSERT INTO workload_metrics (workload, at, node_id, cpu, memory_used, memory_limit, net_rx, net_tx, restarts)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT DO NOTHING`,
			w.Workload, w.At, nodeID, w.CPU, w.MemoryUsed, w.MemoryLimit, w.NetRx, w.NetTx, w.Restarts)
	}
	if b.Len() == 0 {
		return nil
	}
	return s.pool.SendBatch(ctx, b).Close()
}

// NodeMetrics implements Store.
func (s *PostgresStore) NodeMetrics(ctx context.Context, nodeID string, from time.Time, step time.Duration) ([]MetricPoint, error) {
	return s.points(ctx, `SELECT date_bin($3, at, timestamptz '2000-01-01') AS t, avg(cpu), avg(memory_used)::bigint,
			max(memory_total), max(disk_used), max(disk_total), avg(net_rx)::bigint, avg(net_tx)::bigint, 0
		FROM node_metrics WHERE node_id = $1 AND at >= $2 GROUP BY t ORDER BY t`, nodeID, from, step)
}

// WorkloadMetrics implements Store.
// Replicas add up: each workload is averaged over a step, then summed.
func (s *PostgresStore) WorkloadMetrics(ctx context.Context, workloads []string, from time.Time, step time.Duration) ([]MetricPoint, error) {
	return s.points(ctx, `SELECT t, sum(cpu), sum(mem)::bigint, sum(lim)::bigint, 0, 0, sum(rx)::bigint, sum(tx)::bigint, sum(restarts)::bigint
		FROM (SELECT date_bin($3, at, timestamptz '2000-01-01') AS t, workload, avg(cpu) AS cpu, avg(memory_used) AS mem,
				max(memory_limit) AS lim, avg(net_rx) AS rx, avg(net_tx) AS tx, max(restarts) AS restarts
			FROM workload_metrics WHERE workload = ANY($1) AND at >= $2 GROUP BY t, workload) w
		GROUP BY t ORDER BY t`, workloads, from, step)
}

func (s *PostgresStore) points(ctx context.Context, sql string, args ...any) ([]MetricPoint, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MetricPoint{}
	for rows.Next() {
		var p MetricPoint
		if err := rows.Scan(&p.At, &p.CPU, &p.MemoryUsed, &p.MemoryTotal, &p.DiskUsed, &p.DiskTotal, &p.NetRx, &p.NetTx, &p.Restarts); err != nil {
			return nil, err
		}
		p.At = p.At.UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

// RecentNodeSamples implements Store.
func (s *PostgresStore) RecentNodeSamples(ctx context.Context, since time.Time) (map[string]NodeSample, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (node_id) node_id, at, cpu, cpus, memory_used, memory_total, disk_used, disk_total, net_rx, net_tx
		FROM node_metrics WHERE at >= $1 ORDER BY node_id, at DESC`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]NodeSample{}
	for rows.Next() {
		var id string
		var n NodeSample
		if err := rows.Scan(&id, &n.At, &n.CPU, &n.CPUs, &n.MemoryUsed, &n.MemoryTotal, &n.DiskUsed, &n.DiskTotal, &n.NetRx, &n.NetTx); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// RecentWorkloadSamples implements Store.
func (s *PostgresStore) RecentWorkloadSamples(ctx context.Context, since time.Time) ([]WorkloadSample, error) {
	rows, err := s.pool.Query(ctx, `SELECT workload, node_id, at, cpu, memory_used, memory_limit, net_rx, net_tx, restarts
		FROM workload_metrics WHERE at >= $1 ORDER BY workload, at`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkloadSample{}
	for rows.Next() {
		var w WorkloadSample
		if err := rows.Scan(&w.Workload, &w.NodeID, &w.At, &w.CPU, &w.MemoryUsed, &w.MemoryLimit, &w.NetRx, &w.NetTx, &w.Restarts); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// PruneMetrics implements Store.
func (s *PostgresStore) PruneMetrics(ctx context.Context, before time.Time) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM node_metrics WHERE at < $1", before); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, "DELETE FROM workload_metrics WHERE at < $1", before)
	return err
}
