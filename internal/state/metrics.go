package state

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// MetricsMinutes is how long metrics are kept as they came, a minute
	// each. Older ones are an average for each hour.
	MetricsMinutes = 7 * 24 * time.Hour
	// MetricsRetention is how long those are kept.
	MetricsRetention = 30 * 24 * time.Hour
)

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
		// Both copies of a database have its name: the main one's count.
		b.Queue(`INSERT INTO workload_metrics (workload, at, node_id, cpu, memory_used, memory_limit, net_rx, net_tx, restarts)
			SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9 WHERE NOT EXISTS (
			  SELECT 1 FROM failover_parts p JOIN services s ON s.id = p.service_id
			  WHERE p.kind = 'copy' AND p.node_id = $3 AND s.workload = $1 AND s.node_id <> $3)
			ON CONFLICT DO NOTHING`,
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

// NodeCapacity is what a node has, by its newest metrics, and what the
// services placed on it may use and have reserved.
type NodeCapacity struct {
	CPUs        int // 0, with the memory, until the node has sent metrics
	MemoryTotal int64
	MemoryUsed  int64
	CPUPercent  float64 // 100 is every core busy
	DiskUsed    int64
	DiskTotal   int64
	// Services counts replicas too, and Unlimited those of them without a
	// memory limit. MemoryLimits adds up the limits of the others.
	Services       int
	Unlimited      int
	MemoryLimits   int64
	MemoryReserved int64
	CPUReserved    int64 // thousandths of a core
}

// NodeCapacities implements Store.
func (s *PostgresStore) NodeCapacities(ctx context.Context) (map[string]NodeCapacity, error) {
	return nodeCapacities(ctx, s.pool, "")
}

// nodeCapacities leaves one service out of what is used, if given.
func nodeCapacities(ctx context.Context, q querier, except string) (map[string]NodeCapacity, error) {
	rows, err := q.Query(ctx, `SELECT n.id, coalesce(m.cpus, 0), coalesce(m.memory_total, 0), coalesce(m.memory_used, 0),
			coalesce(m.cpu, 0), coalesce(m.disk_used, 0), coalesce(m.disk_total, 0),
			count(p.memory), count(*) FILTER (WHERE p.memory = 0), coalesce(sum(p.memory), 0)::bigint,
			coalesce(sum(p.memory_reserved), 0)::bigint, coalesce(sum(p.cpu_reserved), 0)::bigint
		FROM nodes n
		LEFT JOIN LATERAL (SELECT cpus, memory_total, memory_used, cpu, disk_used, disk_total FROM node_metrics
			WHERE node_id = n.id ORDER BY at DESC LIMIT 1) m ON true
		LEFT JOIN (SELECT pl.node_id, coalesce((s.spec->>'memory_bytes')::bigint, 0) AS memory,
				coalesce((s.spec->>'memory_reserved_bytes')::bigint, 0) AS memory_reserved,
				coalesce((s.spec->>'cpu_reserved_millis')::bigint, 0) AS cpu_reserved
			FROM placements pl JOIN services s ON s.id = pl.service_id WHERE s.id <> $1) p ON p.node_id = n.id
		GROUP BY n.id, m.cpus, m.memory_total, m.memory_used, m.cpu, m.disk_used, m.disk_total`, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]NodeCapacity{}
	for rows.Next() {
		var id string
		var c NodeCapacity
		if err := rows.Scan(&id, &c.CPUs, &c.MemoryTotal, &c.MemoryUsed, &c.CPUPercent, &c.DiskUsed, &c.DiskTotal, &c.Services, &c.Unlimited,
			&c.MemoryLimits, &c.MemoryReserved, &c.CPUReserved); err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, rows.Err()
}

// WorkloadUsage is what a service's replicas used. A limit is each
// replica's, so all but Minutes is that of the replica that used most.
type WorkloadUsage struct {
	// Minutes is how many one-minute samples the longest-measured replica
	// has.
	Minutes       int
	Newest        time.Time
	MemoryNow     int64
	MemoryAverage int64
	MemoryPeak    int64
	CPUNow        float64 // of one core
	CPUAverage    float64
	CPUPeak       float64
}

// WorkloadUsage implements Store.
func (s *PostgresStore) WorkloadUsage(ctx context.Context, workloads []string, since time.Time) (WorkloadUsage, error) {
	var u WorkloadUsage
	var newest *time.Time
	err := s.pool.QueryRow(ctx, `SELECT coalesce(max(n), 0), max(newest), coalesce(max(mem_now), 0), coalesce(max(mem_avg), 0),
			coalesce(max(mem_peak), 0), coalesce(max(cpu_now), 0), coalesce(max(cpu_avg), 0), coalesce(max(cpu_peak), 0)
		FROM (SELECT count(*) AS n, max(at) AS newest, (array_agg(memory_used ORDER BY at DESC))[1] AS mem_now,
				avg(memory_used)::bigint AS mem_avg, max(memory_used) AS mem_peak,
				(array_agg(cpu ORDER BY at DESC))[1]::float8 AS cpu_now, avg(cpu)::float8 AS cpu_avg, max(cpu)::float8 AS cpu_peak
			FROM workload_metrics WHERE workload = ANY($1) AND at >= $2 GROUP BY workload) w`, workloads, since).
		Scan(&u.Minutes, &newest, &u.MemoryNow, &u.MemoryAverage, &u.MemoryPeak, &u.CPUNow, &u.CPUAverage, &u.CPUPeak)
	if newest != nil {
		u.Newest = newest.UTC()
	}
	return u, err
}

// hourOf is the start of the hour a row is of.
const hourOf = "date_bin('1 hour', at, timestamptz '2000-01-01')"

// thinMetrics makes one row of each hour before $1, at its start, out of the
// rows of its minutes. An hour that was done has nothing off its start. Use is
// averaged and requests are added up, so charts read both kinds alike.
var thinMetrics = []string{
	`WITH hours AS (SELECT DISTINCT node_id, ` + hourOf + ` AS h FROM node_metrics WHERE at < $1 AND at <> ` + hourOf + `),
	old AS (DELETE FROM node_metrics m USING hours WHERE m.node_id = hours.node_id AND m.at >= h AND m.at < h + interval '1 hour' RETURNING h, m.*)
	INSERT INTO node_metrics (node_id, at, cpu, cpus, memory_used, memory_total, disk_used, disk_total, net_rx, net_tx)
	SELECT node_id, h, avg(cpu), max(cpus), avg(memory_used)::bigint, max(memory_total), max(disk_used), max(disk_total), avg(net_rx)::bigint, avg(net_tx)::bigint
	FROM old GROUP BY node_id, h`,
	`WITH hours AS (SELECT DISTINCT workload, ` + hourOf + ` AS h FROM workload_metrics WHERE at < $1 AND at <> ` + hourOf + `),
	old AS (DELETE FROM workload_metrics m USING hours WHERE m.workload = hours.workload AND m.at >= h AND m.at < h + interval '1 hour' RETURNING h, m.*)
	INSERT INTO workload_metrics (workload, at, node_id, cpu, memory_used, memory_limit, net_rx, net_tx, restarts)
	SELECT workload, h, max(node_id), avg(cpu), avg(memory_used)::bigint, max(memory_limit), avg(net_rx)::bigint, avg(net_tx)::bigint, max(restarts)
	FROM old GROUP BY workload, h`,
	`WITH hours AS (SELECT DISTINCT workload, node_id, ` + hourOf + ` AS h FROM workload_traffic WHERE at < $1 AND at <> ` + hourOf + `),
	old AS (DELETE FROM workload_traffic m USING hours WHERE m.workload = hours.workload AND m.node_id = hours.node_id AND m.at >= h AND m.at < h + interval '1 hour' RETURNING h, m.*)
	INSERT INTO workload_traffic (workload, at, node_id, ok, redirects, client_errors, server_errors, bytes, latency)
	SELECT workload, h, node_id, sum(ok)::bigint, sum(redirects)::bigint, sum(client_errors)::bigint, sum(server_errors)::bigint, sum(bytes)::bigint, ` + latencySums + `
	FROM old GROUP BY workload, node_id, h`,
	`WITH hours AS (SELECT DISTINCT workload, peer, node_id, ` + hourOf + ` AS h FROM workload_links WHERE at < $1 AND at <> ` + hourOf + `),
	old AS (DELETE FROM workload_links m USING hours WHERE m.workload = hours.workload AND m.peer = hours.peer AND m.node_id = hours.node_id AND m.at >= h AND m.at < h + interval '1 hour' RETURNING h, m.*)
	INSERT INTO workload_links (workload, peer, at, node_id, bytes, opened)
	SELECT workload, peer, h, node_id, sum(bytes)::bigint, sum(opened)::bigint
	FROM old GROUP BY workload, peer, node_id, h`,
}

// PruneMetrics implements Store.
func (s *PostgresStore) PruneMetrics(ctx context.Context, before, minutes time.Time) error {
	for _, table := range []string{"node_metrics", "workload_metrics", "workload_traffic", "workload_links"} {
		if _, err := s.pool.Exec(ctx, "DELETE FROM "+table+" WHERE at < $1", before); err != nil {
			return err
		}
	}
	for _, sql := range thinMetrics {
		if _, err := s.pool.Exec(ctx, sql, minutes.UTC().Truncate(time.Hour)); err != nil {
			return err
		}
	}
	return nil
}
