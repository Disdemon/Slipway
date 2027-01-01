package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Cloudflare's cache and the servers' tunnels. See docs/adr/0087-cloudflare.md.

// Tunnel is a server's connection to Cloudflare.
type Tunnel struct {
	NodeID    string
	AccountID string
	// TunnelID is Cloudflare's name for it, and Name the one a person sees
	// there.
	TunnelID string
	Name     string
	// Token is what the server signs in with.
	Token string
	// Removing is set while its domains leave it, before it is deleted.
	Removing  bool
	CreatedAt time.Time
}

// tunnelZone is what a tunnel's DNS name ends in.
const tunnelZone = ".cfargotunnel.com"

// Target is what the CNAME record of a domain behind the tunnel says.
func (t Tunnel) Target() string { return t.TunnelID + tunnelZone }

// Tunnels implements Store.
func (s *PostgresStore) Tunnels(ctx context.Context) ([]Tunnel, error) {
	rows, err := s.pool.Query(ctx, "SELECT node_id, account_id, tunnel_id, name, token, removing, created_at FROM tunnels ORDER BY created_at, node_id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Tunnel, error) {
		var t Tunnel
		if err := row.Scan(&t.NodeID, &t.AccountID, &t.TunnelID, &t.Name, &t.Token, &t.Removing, &t.CreatedAt); err != nil {
			return t, err
		}
		var err error
		t.Token, err = s.keys.openString(settingsScope, labelTunnelToken, t.Token)
		return t, err
	})
}

// AddTunnel implements Store. ErrConflict if the server already has one.
func (s *PostgresStore) AddTunnel(ctx context.Context, t Tunnel) error {
	sealed, err := s.keys.sealString(settingsScope, labelTunnelToken, t.Token)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO tunnels (node_id, account_id, tunnel_id, name, token, created_at) VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT DO NOTHING`, t.NodeID, t.AccountID, t.TunnelID, t.Name, sealed, t.CreatedAt)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrConflict, errors.New("the server already has a tunnel"))
	}
	return err
}

// RemoveTunnel implements Store: it marks a server's tunnel as leaving.
func (s *PostgresStore) RemoveTunnel(ctx context.Context, nodeID string) error {
	tag, err := s.pool.Exec(ctx, "UPDATE tunnels SET removing = true WHERE node_id = $1", nodeID)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, errors.New("the server has no tunnel"))
	}
	return err
}

// DeleteTunnel implements Store: it forgets a tunnel deleted at Cloudflare.
func (s *PostgresStore) DeleteTunnel(ctx context.Context, tunnelID string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM tunnels WHERE tunnel_id = $1", tunnelID)
	return err
}

// SetNodeDashboard implements Store.
func (s *PostgresStore) SetNodeDashboard(ctx context.Context, nodeID, domain string) error {
	_, err := s.pool.Exec(ctx, "UPDATE nodes SET dashboard = $2 WHERE id = $1 AND dashboard <> $2", nodeID, domain)
	return err
}

// Dashboards implements Store: the dashboard's domain at each server that
// serves it.
func (s *PostgresStore) Dashboards(ctx context.Context) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, "SELECT id, dashboard FROM nodes WHERE dashboard <> ''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, domain string
		if err := rows.Scan(&id, &domain); err != nil {
			return nil, err
		}
		out[id] = domain
	}
	return out, rows.Err()
}

// CloudflareChange changes what Cloudflare does for a domain; nil leaves a
// setting as it is.
type CloudflareChange struct {
	Proxied *bool `json:"proxied"`
	NoCache *bool `json:"no_cache"`
}

// SetDomainCloudflare implements Store. The service is not deployed again:
// only the DNS records and the servers' proxies depend on it.
func (s *PostgresStore) SetDomainCloudflare(ctx context.Context, project, host string, ch CloudflareChange) (Change, error) {
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE service_domains d SET proxied = coalesce($3, d.proxied), no_cache = coalesce($4, d.no_cache)
			 FROM services sv JOIN environments e ON e.id = sv.environment_id JOIN projects p ON p.id = e.project_id
			 WHERE d.service_id = sv.id AND p.name = $1 AND d.host = lower($2)`, project, host, ch.Proxied, ch.NoCache)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return kindError(ErrNotFound, fmt.Errorf("no domain %s in project %s", host, project))
		}
		rows, err := tx.Query(ctx, "UPDATE nodes SET generation = generation + 1 RETURNING id")
		if err != nil {
			return err
		}
		change.Nodes, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return change, err
}

// CachedHost is a domain whose answers Cloudflare may store.
type CachedHost struct {
	Host    string
	Project string
	// Version stands for what the domain answers with now: the deploys of
	// the services behind it, and its rules.
	Version string
	// Cleared is the version the cache was last cleared for, at ClearedAt,
	// and AgainAt when it is to be cleared once more.
	Cleared   string
	ClearedAt *time.Time
	AgainAt   *time.Time
}

// CachedHosts implements Store: the domains that go through Cloudflare's
// proxy or a tunnel.
func (s *PostgresStore) CachedHosts(ctx context.Context) ([]CachedHost, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT d.host, p.name,
		   CASE WHEN d.no_cache THEN 'off' ELSE md5(d.port || coalesce(d.rules::text, '')) || ' ' || coalesce((
		     SELECT string_agg(x.id::text || ':' || coalesce((SELECT max(dl.number) FROM deploys dl WHERE dl.service_id = x.id AND dl.status = 'succeeded'), 0), ',' ORDER BY x.id)
		     FROM services x WHERE x.id = s.id OR x.environment_id = s.environment_id AND x.name IN (
		       SELECT r->>'service' FROM jsonb_array_elements(CASE jsonb_typeof(d.rules->'paths') WHEN 'array' THEN d.rules->'paths' ELSE '[]' END) r)), '') END,
		   coalesce(c.version, ''), c.cleared_at, c.again_at
		 FROM service_domains d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id LEFT JOIN cache_clears c ON c.host = d.host
		 WHERE d.proxied OR EXISTS (SELECT 1 FROM dns_records r WHERE r.host = d.host AND r.proxied)
		 ORDER BY d.host`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CachedHost, error) {
		var h CachedHost
		return h, row.Scan(&h.Host, &h.Project, &h.Version, &h.Cleared, &h.ClearedAt, &h.AgainAt)
	})
}

// CacheCleared implements Store: the cache of the hosts was cleared now, and
// is to be cleared again at again unless that is nil.
func (s *PostgresStore) CacheCleared(ctx context.Context, hosts []CachedHost, now time.Time, again *time.Time) error {
	batch := &pgx.Batch{}
	for _, h := range hosts {
		batch.Queue(`INSERT INTO cache_clears (host, version, cleared_at, again_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (host) DO UPDATE SET version = EXCLUDED.version, cleared_at = EXCLUDED.cleared_at, again_at = EXCLUDED.again_at`,
			h.Host, h.Version, now, again)
	}
	// Nothing is remembered of domains that are gone.
	batch.Queue("DELETE FROM cache_clears c WHERE NOT EXISTS (SELECT 1 FROM service_domains d WHERE d.host = c.host)")
	return s.pool.SendBatch(ctx, batch).Close()
}

// ReplaceDNSRecords implements Store: it stores a host's records as they are
// after DokForge replaced them all.
func (s *PostgresStore) ReplaceDNSRecords(ctx context.Context, host string, records []DNSRecord) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM dns_records WHERE host = $1", host); err != nil {
			return err
		}
		for _, r := range records {
			if _, err := tx.Exec(ctx,
				"INSERT INTO dns_records (host, type, content, zone_id, record_id, proxied, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)",
				r.Host, r.Type, r.Content, r.ZoneID, r.RecordID, r.Proxied, r.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
}
