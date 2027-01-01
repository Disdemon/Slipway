package state

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/traffic"
)

// TrafficSample is the requests of a workload over a stretch of time.
type TrafficSample struct {
	Workload string
	At       time.Time
	traffic.Counts
}

// SaveTraffic implements Store. Like SaveMetrics, it leaves a minute already
// stored as it is.
func (s *PostgresStore) SaveTraffic(ctx context.Context, nodeID string, samples []TrafficSample) error {
	if len(samples) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, t := range samples {
		latency := make([]int64, traffic.Buckets)
		for i, n := range t.Latency {
			latency[i] = int64(n)
		}
		b.Queue(`INSERT INTO workload_traffic (workload, at, node_id, ok, redirects, client_errors, server_errors, bytes, latency)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT DO NOTHING`,
			t.Workload, t.At, nodeID, int64(t.OK), int64(t.Redirects), int64(t.ClientErrors), int64(t.ServerErrors), int64(t.Bytes), latency)
	}
	return s.pool.SendBatch(ctx, b).Close()
}

// latencySums adds up each count of the latency column.
var latencySums = func() string {
	var sums []string
	for i := range traffic.Buckets {
		sums = append(sums, fmt.Sprintf("coalesce(sum(latency[%d]), 0)::bigint", i+1))
	}
	return "ARRAY[" + strings.Join(sums, ", ") + "]"
}()

// Traffic implements Store.
func (s *PostgresStore) Traffic(ctx context.Context, workloads []string, from time.Time, step time.Duration) ([]TrafficSample, error) {
	rows, err := s.pool.Query(ctx, `SELECT workload, date_bin($3, at, timestamptz '2000-01-01') AS t, sum(ok)::bigint, sum(redirects)::bigint,
			sum(client_errors)::bigint, sum(server_errors)::bigint, sum(bytes)::bigint, `+latencySums+`
		FROM workload_traffic WHERE workload = ANY($1) AND at >= $2 GROUP BY workload, t ORDER BY t, workload`, workloads, from, step)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TrafficSample, error) {
		var t TrafficSample
		var n [5]int64
		var latency []int64
		if err := row.Scan(&t.Workload, &t.At, &n[0], &n[1], &n[2], &n[3], &n[4], &latency); err != nil {
			return t, err
		}
		t.At = t.At.UTC()
		t.OK, t.Redirects, t.ClientErrors, t.ServerErrors, t.Bytes = uint64(n[0]), uint64(n[1]), uint64(n[2]), uint64(n[3]), uint64(n[4])
		for i := range min(len(latency), traffic.Buckets) {
			t.Latency[i] = uint64(latency[i])
		}
		return t, nil
	})
}

// RequestSample is how many requests a workload got in a minute, and how
// many of them failed on the server.
type RequestSample struct {
	Workload         string
	At               time.Time
	Requests, Failed int64
}

// RecentRequests implements Store.
func (s *PostgresStore) RecentRequests(ctx context.Context, since time.Time) ([]RequestSample, error) {
	rows, err := s.pool.Query(ctx, `SELECT workload, at, (ok + redirects + client_errors + server_errors)::bigint, server_errors
		FROM workload_traffic WHERE at >= $1`, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (r RequestSample, err error) {
		err = row.Scan(&r.Workload, &r.At, &r.Requests, &r.Failed)
		return r, err
	})
}

// LinkSample is what a workload sent another one over a stretch of time.
type LinkSample struct {
	Workload, Peer string
	At             time.Time
	Bytes          int64
	// Opened is how many connections Workload started to Peer.
	Opened int64
}

// SaveLinks implements Store. Like SaveMetrics, it leaves a minute already
// stored as it is.
func (s *PostgresStore) SaveLinks(ctx context.Context, nodeID string, samples []LinkSample) error {
	if len(samples) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, l := range samples {
		b.Queue(`INSERT INTO workload_links (workload, peer, at, node_id, bytes, opened)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, l.Workload, l.Peer, l.At, nodeID, l.Bytes, l.Opened)
	}
	return s.pool.SendBatch(ctx, b).Close()
}

// Links implements Store.
func (s *PostgresStore) Links(ctx context.Context, workloads []string, from time.Time, step time.Duration) ([]LinkSample, error) {
	rows, err := s.pool.Query(ctx, `SELECT workload, peer, date_bin($3, at, timestamptz '2000-01-01') AS t, sum(bytes)::bigint, sum(opened)::bigint
		FROM workload_links WHERE workload = ANY($1) AND peer = ANY($1) AND at >= $2
		GROUP BY workload, peer, t ORDER BY t, workload, peer`, workloads, from, step)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (l LinkSample, err error) {
		err = row.Scan(&l.Workload, &l.Peer, &l.At, &l.Bytes, &l.Opened)
		l.At = l.At.UTC()
		return l, err
	})
}
