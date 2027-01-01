package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Uptime checks, probes, status pages and incidents: see
// docs/adr/0041-uptime.md.

// Check statuses.
const (
	UptimeUp      = "up"
	UptimeDown    = "down"
	UptimeUnknown = "unknown"
	// UptimeMaintenance is a check of a service in maintenance mode: it is
	// not run, and counts neither as up nor as down.
	UptimeMaintenance = "maintenance"
)

// Retention of uptime data.
const (
	UptimeResultsRetention = 7 * 24 * time.Hour
	UptimeDaysRetention    = 90 * 24 * time.Hour
)

// UptimeCheck is a check of a public address.
type UptimeCheck struct {
	ID      int64  `json:"id"`
	Project string `json:"project"`
	// Environment and Service are set for an auto check of a domain.
	Environment    string     `json:"environment,omitempty"`
	Service        string     `json:"service,omitempty"`
	Domain         string     `json:"domain,omitempty"`
	Auto           bool       `json:"auto"`
	Name           string     `json:"name"`
	Kind           string     `json:"kind"`
	Target         string     `json:"target"`
	ExpectedStatus int        `json:"expected_status"`
	Keyword        string     `json:"keyword,omitempty"`
	Interval       int        `json:"interval_seconds"`
	Timeout        int        `json:"timeout_seconds"`
	Enabled        bool       `json:"enabled"`
	Status         string     `json:"status"`
	StatusSince    *time.Time `json:"status_since,omitempty"`
	LastCheckedAt  *time.Time `json:"last_checked_at,omitempty"`
	LastLatencyMS  int        `json:"last_latency_ms"`
	LastError      string     `json:"last_error,omitempty"`
	CertExpiresAt  *time.Time `json:"cert_expires_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// UptimeCheckUpdate changes a check; nil fields stay.
type UptimeCheckUpdate struct {
	Name           *string `json:"name,omitempty"`
	Target         *string `json:"target,omitempty"`
	Kind           *string `json:"kind,omitempty"`
	ExpectedStatus *int    `json:"expected_status,omitempty"`
	Keyword        *string `json:"keyword,omitempty"`
	Interval       *int    `json:"interval_seconds,omitempty"`
	Timeout        *int    `json:"timeout_seconds,omitempty"`
	Enabled        *bool   `json:"enabled,omitempty"`
}

// UptimeResult is one run of a check from one place.
type UptimeResult struct {
	CheckID     int64     `json:"check_id"`
	Location    string    `json:"location"`
	At          time.Time `json:"at"`
	OK          bool      `json:"ok"`
	StatusCode  int       `json:"status_code,omitempty"`
	LatencyMS   int       `json:"latency_ms"`
	Error       string    `json:"error,omitempty"`
	CertExpires time.Time `json:"-"`
}

// UptimeVerdict is what the places that ran a check agree on.
type UptimeVerdict struct {
	Status      string
	At          time.Time
	LatencyMS   int
	Error       string
	CertExpires *time.Time
}

// UptimeDay is a day of a check.
type UptimeDay struct {
	CheckID     int64     `json:"check_id"`
	Day         time.Time `json:"day"`
	UpSeconds   int       `json:"up_seconds"`
	DownSeconds int       `json:"down_seconds"`
	LatencyMS   int       `json:"latency_ms"`
}

// Probe is a machine outside the cluster that runs checks.
type Probe struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Prefix      string     `json:"prefix"`
	CreatedAt   time.Time  `json:"created_at"`
	LastSeenAt  *time.Time `json:"last_seen_at,omitempty"`
	LastAddress string     `json:"last_address,omitempty"`
	Hash        []byte     `json:"-"`
}

// StatusPage is a public page of checks.
type StatusPage struct {
	ID          int64         `json:"id"`
	Slug        string        `json:"slug"`
	Title       string        `json:"title"`
	Domain      string        `json:"domain,omitempty"`
	Description string        `json:"description,omitempty"`
	LogoURL     string        `json:"logo_url,omitempty"`
	Accent      string        `json:"accent,omitempty"`
	Groups      []StatusGroup `json:"groups"`
	CreatedAt   time.Time     `json:"created_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
}

// StatusGroup is a titled group of components on a page.
type StatusGroup struct {
	Name       string            `json:"name"`
	Components []StatusComponent `json:"components"`
}

// StatusComponent is a check on a page, under the name the page gives it.
type StatusComponent struct {
	CheckID int64  `json:"check_id"`
	Name    string `json:"name"`
}

// CheckIDs lists the page's checks.
func (p StatusPage) CheckIDs() []int64 {
	var ids []int64
	for _, g := range p.Groups {
		for _, c := range g.Components {
			ids = append(ids, c.CheckID)
		}
	}
	return ids
}

// Incident statuses and impacts.
const (
	IncidentInvestigating = "investigating"
	IncidentIdentified    = "identified"
	IncidentMonitoring    = "monitoring"
	IncidentResolved      = "resolved"

	ImpactMinor       = "minor"
	ImpactMajor       = "major"
	ImpactMaintenance = "maintenance"
)

// Incident is an outage or a notice on status pages.
type Incident struct {
	ID         int64            `json:"id"`
	CheckID    int64            `json:"check_id,omitempty"`
	PageID     int64            `json:"page_id,omitempty"`
	Title      string           `json:"title"`
	Status     string           `json:"status"`
	Impact     string           `json:"impact"`
	Auto       bool             `json:"auto"`
	StartedAt  time.Time        `json:"started_at"`
	ResolvedAt *time.Time       `json:"resolved_at,omitempty"`
	Updates    []IncidentUpdate `json:"updates"`
}

// IncidentUpdate is a message on an incident.
type IncidentUpdate struct {
	ID        int64     `json:"id"`
	Status    string    `json:"status"`
	Message   string    `json:"message"`
	By        string    `json:"by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// IncidentFilter chooses incidents: those of the checks or of the page,
// started since Since or still open.
type IncidentFilter struct {
	CheckIDs []int64
	PageID   int64
	All      bool
	Since    time.Time
	Limit    int
}

const checkCols = `c.id, p.name, coalesce(e.name, ''), coalesce(s.name, ''), c.domain, c.auto, c.name, c.kind, c.target,
	c.expected_status, c.keyword, c.interval_seconds, c.timeout_seconds, c.enabled, c.status, c.status_since,
	c.last_checked_at, c.last_latency_ms, c.last_error, c.cert_expires_at, c.created_at`

const checkFrom = ` FROM uptime_checks c JOIN projects p ON p.id = c.project_id
	LEFT JOIN services s ON s.id = c.service_id LEFT JOIN environments e ON e.id = s.environment_id`

func scanCheck(row pgx.Row) (UptimeCheck, error) {
	var c UptimeCheck
	err := row.Scan(&c.ID, &c.Project, &c.Environment, &c.Service, &c.Domain, &c.Auto, &c.Name, &c.Kind, &c.Target,
		&c.ExpectedStatus, &c.Keyword, &c.Interval, &c.Timeout, &c.Enabled, &c.Status, &c.StatusSince,
		&c.LastCheckedAt, &c.LastLatencyMS, &c.LastError, &c.CertExpiresAt, &c.CreatedAt)
	return c, err
}

// ListUptimeChecks implements Store, by project then name.
func (s *PostgresStore) ListUptimeChecks(ctx context.Context) ([]UptimeCheck, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+checkCols+checkFrom+" ORDER BY p.name, c.auto DESC, c.name, c.id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UptimeCheck, error) { return scanCheck(r) })
}

// GetUptimeCheck implements Store.
func (s *PostgresStore) GetUptimeCheck(ctx context.Context, id int64) (UptimeCheck, error) {
	c, err := scanCheck(s.pool.QueryRow(ctx, "SELECT "+checkCols+checkFrom+" WHERE c.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, kindError(ErrNotFound, fmt.Errorf("no uptime check #%d", id))
	}
	return c, err
}

// CreateUptimeCheck implements Store: a check people add.
func (s *PostgresStore) CreateUptimeCheck(ctx context.Context, c UptimeCheck, now time.Time) (UptimeCheck, error) {
	pid, err := projectIDOf(ctx, s.pool, c.Project)
	if err != nil {
		return c, err
	}
	var id int64
	err = s.pool.QueryRow(ctx,
		`INSERT INTO uptime_checks (project_id, name, kind, target, expected_status, keyword, interval_seconds, timeout_seconds, enabled, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		pid, clip(c.Name, 200), c.Kind, c.Target, c.ExpectedStatus, c.Keyword, c.Interval, c.Timeout, c.Enabled, now).Scan(&id)
	if err != nil {
		return c, err
	}
	return s.GetUptimeCheck(ctx, id)
}

// UpdateUptimeCheck implements Store. Changing what a check checks starts
// its status afresh.
func (s *PostgresStore) UpdateUptimeCheck(ctx context.Context, id int64, u UptimeCheckUpdate) (UptimeCheck, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE uptime_checks SET
		   name = coalesce($2, name), target = coalesce($3, target), kind = coalesce($4, kind),
		   expected_status = coalesce($5, expected_status), keyword = coalesce($6, keyword),
		   interval_seconds = coalesce($7, interval_seconds), timeout_seconds = coalesce($8, timeout_seconds),
		   enabled = coalesce($9, enabled),
		   status = CASE WHEN $3::text IS NOT NULL OR $4::text IS NOT NULL OR $5::int IS NOT NULL OR $6::text IS NOT NULL OR $9::bool IS NOT NULL
		                 THEN 'unknown' ELSE status END,
		   status_since = CASE WHEN $3::text IS NOT NULL OR $4::text IS NOT NULL OR $5::int IS NOT NULL OR $6::text IS NOT NULL OR $9::bool IS NOT NULL
		                 THEN NULL ELSE status_since END
		 WHERE id = $1`,
		id, u.Name, u.Target, u.Kind, u.ExpectedStatus, u.Keyword, u.Interval, u.Timeout, u.Enabled)
	if err != nil {
		return UptimeCheck{}, err
	}
	if tag.RowsAffected() == 0 {
		return UptimeCheck{}, kindError(ErrNotFound, fmt.Errorf("no uptime check #%d", id))
	}
	return s.GetUptimeCheck(ctx, id)
}

// DeleteUptimeCheck implements Store. Auto checks go with their domain.
func (s *PostgresStore) DeleteUptimeCheck(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM uptime_checks WHERE id = $1 AND NOT auto", id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var auto bool
		if err := s.pool.QueryRow(ctx, "SELECT auto FROM uptime_checks WHERE id = $1", id).Scan(&auto); err == nil && auto {
			return kindError(ErrInvalid, errors.New("a domain's check goes when the domain does; turn it off instead"))
		}
		return kindError(ErrNotFound, fmt.Errorf("no uptime check #%d", id))
	}
	return nil
}

// SyncDomainChecks implements Store: every service domain outside previews
// gets an auto check, and auto checks of domains that are gone are removed.
func (s *PostgresStore) SyncDomainChecks(ctx context.Context, now time.Time) (added, removed int64, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`DELETE FROM uptime_checks c WHERE c.auto AND NOT EXISTS (
			   SELECT 1 FROM service_domains d JOIN services s ON s.id = d.service_id
			   WHERE d.host = c.domain AND s.id = c.service_id
			     AND NOT EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = s.environment_id))`)
		if err != nil {
			return err
		}
		removed = tag.RowsAffected()
		tag, err = tx.Exec(ctx,
			`INSERT INTO uptime_checks (project_id, service_id, domain, auto, name, kind, target, created_at)
			 SELECT s.project_id, s.id, d.host, true, d.host, 'http', 'https://' || d.host || '/', $1
			 FROM service_domains d JOIN services s ON s.id = d.service_id
			 WHERE NOT EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = s.environment_id)
			   AND NOT EXISTS (SELECT 1 FROM uptime_checks c WHERE c.auto AND c.domain = d.host)`, now)
		if err != nil {
			return err
		}
		added = tag.RowsAffected()
		return nil
	})
	return added, removed, err
}

// RecordUptimeResults implements Store. Results for checks that no longer
// exist are dropped.
func (s *PostgresStore) RecordUptimeResults(ctx context.Context, results []UptimeResult) error {
	if len(results) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, r := range results {
			tag, err := tx.Exec(ctx,
				`INSERT INTO uptime_results (check_id, location, at, ok, status_code, latency_ms, error)
				 SELECT $1, $2, $3, $4, $5, $6, $7 WHERE EXISTS (SELECT 1 FROM uptime_checks WHERE id = $1)`,
				r.CheckID, clip(r.Location, 100), r.At, r.OK, r.StatusCode, r.LatencyMS, clip(r.Error, 500))
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 || !r.OK {
				continue
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO uptime_days (check_id, day, latency_sum, latency_n) VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date, $3, 1)
				 ON CONFLICT (check_id, day) DO UPDATE SET latency_sum = uptime_days.latency_sum + $3, latency_n = uptime_days.latency_n + 1`,
				r.CheckID, r.At, r.LatencyMS); err != nil {
				return err
			}
			if !r.CertExpires.IsZero() {
				if _, err := tx.Exec(ctx, "UPDATE uptime_checks SET cert_expires_at = $2 WHERE id = $1", r.CheckID, r.CertExpires); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// UptimeResultsSince implements Store, oldest first.
func (s *PostgresStore) UptimeResultsSince(ctx context.Context, checkID int64, since time.Time) ([]UptimeResult, error) {
	q := `SELECT check_id, location, at, ok, status_code, latency_ms, error FROM uptime_results WHERE at >= $1`
	args := []any{since}
	if checkID > 0 {
		q += " AND check_id = $2"
		args = append(args, checkID)
	}
	rows, err := s.pool.Query(ctx, q+" ORDER BY at, check_id LIMIT 200000", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UptimeResult, error) {
		var u UptimeResult
		err := r.Scan(&u.CheckID, &u.Location, &u.At, &u.OK, &u.StatusCode, &u.LatencyMS, &u.Error)
		return u, err
	})
}

// SetUptimeVerdicts implements Store: each check's status and its latest
// run, and how long it spent up or down since the last verdicts.
func (s *PostgresStore) SetUptimeVerdicts(ctx context.Context, verdicts map[int64]UptimeVerdict, elapsed time.Duration, now time.Time) error {
	secs := int(elapsed.Seconds())
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for id, v := range verdicts {
			var at *time.Time
			if !v.At.IsZero() {
				at = &v.At
			}
			if _, err := tx.Exec(ctx,
				`UPDATE uptime_checks SET
				   status_since = CASE WHEN status = $2 AND status_since IS NOT NULL THEN status_since ELSE $3 END,
				   status = $2, last_checked_at = coalesce($4, last_checked_at),
				   last_latency_ms = CASE WHEN $4::timestamptz IS NULL THEN last_latency_ms ELSE $5 END,
				   last_error = CASE WHEN $4::timestamptz IS NULL THEN last_error ELSE $6 END
				 WHERE id = $1`, id, v.Status, now, at, v.LatencyMS, clip(v.Error, 500)); err != nil {
				return err
			}
			if secs <= 0 || v.Status == UptimeUnknown || v.Status == UptimeMaintenance {
				continue
			}
			up, down := secs, 0
			if v.Status == UptimeDown {
				up, down = 0, secs
			}
			if _, err := tx.Exec(ctx,
				`INSERT INTO uptime_days (check_id, day, up_seconds, down_seconds) VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date, $3, $4)
				 ON CONFLICT (check_id, day) DO UPDATE SET up_seconds = uptime_days.up_seconds + $3, down_seconds = uptime_days.down_seconds + $4`,
				id, now, up, down); err != nil {
				return err
			}
		}
		return nil
	})
}

// UptimeDays implements Store: the days since since of the checks, oldest
// first.
func (s *PostgresStore) UptimeDays(ctx context.Context, ids []int64, since time.Time) ([]UptimeDay, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT check_id, day, up_seconds, down_seconds, CASE WHEN latency_n > 0 THEN latency_sum / latency_n ELSE 0 END
		 FROM uptime_days WHERE check_id = ANY($1) AND day >= ($2::timestamptz AT TIME ZONE 'UTC')::date ORDER BY day, check_id`, ids, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UptimeDay, error) {
		var d UptimeDay
		err := r.Scan(&d.CheckID, &d.Day, &d.UpSeconds, &d.DownSeconds, &d.LatencyMS)
		return d, err
	})
}

// PruneUptime implements Store.
func (s *PostgresStore) PruneUptime(ctx context.Context, now time.Time) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM uptime_results WHERE at < $1", now.Add(-UptimeResultsRetention)); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, "DELETE FROM uptime_days WHERE day < ($1::timestamptz AT TIME ZONE 'UTC')::date", now.Add(-UptimeDaysRetention)); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, "DELETE FROM incidents WHERE resolved_at < $1", now.Add(-UptimeDaysRetention))
	return err
}

// Probes.

// CreateProbe implements Store.
func (s *PostgresStore) CreateProbe(ctx context.Context, p Probe) (Probe, error) {
	_, err := s.pool.Exec(ctx, "INSERT INTO uptime_probes (id, name, token_hash, prefix, created_at) VALUES ($1, $2, $3, $4, $5)",
		p.ID, p.Name, p.Hash, p.Prefix, p.CreatedAt)
	if isUniqueViolation(err) {
		return p, kindError(ErrConflict, fmt.Errorf("a probe named %s already exists", p.Name))
	}
	return p, err
}

const probeCols = "id, name, prefix, created_at, last_seen_at, last_address, token_hash"

func scanProbe(row pgx.Row) (Probe, error) {
	var p Probe
	err := row.Scan(&p.ID, &p.Name, &p.Prefix, &p.CreatedAt, &p.LastSeenAt, &p.LastAddress, &p.Hash)
	return p, err
}

// ListProbes implements Store.
func (s *PostgresStore) ListProbes(ctx context.Context) ([]Probe, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+probeCols+" FROM uptime_probes ORDER BY name")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Probe, error) { return scanProbe(r) })
}

// ProbeByHash implements Store.
func (s *PostgresStore) ProbeByHash(ctx context.Context, hash []byte) (Probe, error) {
	p, err := scanProbe(s.pool.QueryRow(ctx, "SELECT "+probeCols+" FROM uptime_probes WHERE token_hash = $1", hash))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, kindError(ErrNotFound, errors.New("no such probe"))
	}
	return p, err
}

// TouchProbe implements Store.
func (s *PostgresStore) TouchProbe(ctx context.Context, id, address string, now time.Time) error {
	_, err := s.pool.Exec(ctx, "UPDATE uptime_probes SET last_seen_at = $2, last_address = $3 WHERE id = $1", id, now, clip(address, 100))
	return err
}

// DeleteProbe implements Store.
func (s *PostgresStore) DeleteProbe(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM uptime_probes WHERE id = $1 OR name = $1", id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no probe %s", id))
	}
	return nil
}

// Status pages.

const pageCols = "id, slug, title, coalesce(domain, ''), description, logo_url, accent, groups, created_at, updated_at"

func scanPage(row pgx.Row) (StatusPage, error) {
	var p StatusPage
	var groups []byte
	if err := row.Scan(&p.ID, &p.Slug, &p.Title, &p.Domain, &p.Description, &p.LogoURL, &p.Accent, &groups, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return p, err
	}
	p.Groups = []StatusGroup{}
	return p, json.Unmarshal(groups, &p.Groups)
}

// ListStatusPages implements Store.
func (s *PostgresStore) ListStatusPages(ctx context.Context) ([]StatusPage, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+pageCols+" FROM status_pages ORDER BY title, id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (StatusPage, error) { return scanPage(r) })
}

// GetStatusPage implements Store: by ID, slug or domain.
func (s *PostgresStore) GetStatusPage(ctx context.Context, id int64, slug, domain string) (StatusPage, error) {
	p, err := scanPage(s.pool.QueryRow(ctx, "SELECT "+pageCols+" FROM status_pages WHERE id = $1 OR slug = $2 OR (domain = $3 AND $3 <> '')",
		id, slug, domain))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, kindError(ErrNotFound, errors.New("no such status page"))
	}
	return p, err
}

// SaveStatusPage implements Store: creates the page when its ID is 0, else
// replaces it.
func (s *PostgresStore) SaveStatusPage(ctx context.Context, p StatusPage, now time.Time) (StatusPage, error) {
	groups, err := json.Marshal(p.Groups)
	if err != nil {
		return p, err
	}
	var domain any
	if p.Domain != "" {
		domain = p.Domain
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if p.Domain != "" {
			var taken, own bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM service_domains WHERE host = $1), EXISTS (SELECT 1 FROM panel_addresses WHERE domain = lower($1))",
				p.Domain).Scan(&taken, &own); err != nil {
				return err
			}
			if taken {
				return kindError(ErrConflict, fmt.Errorf("%s is a service's domain", p.Domain))
			}
			if own {
				return kindError(ErrConflict, fmt.Errorf("%s is the dashboard's own domain", p.Domain))
			}
		}
		if p.ID == 0 {
			return tx.QueryRow(ctx,
				`INSERT INTO status_pages (slug, title, domain, description, logo_url, accent, groups, created_at, updated_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8) RETURNING id`,
				p.Slug, p.Title, domain, p.Description, p.LogoURL, p.Accent, groups, now).Scan(&p.ID)
		}
		tag, err := tx.Exec(ctx,
			`UPDATE status_pages SET slug = $2, title = $3, domain = $4, description = $5, logo_url = $6, accent = $7, groups = $8, updated_at = $9
			 WHERE id = $1`, p.ID, p.Slug, p.Title, domain, p.Description, p.LogoURL, p.Accent, groups, now)
		if err == nil && tag.RowsAffected() == 0 {
			return kindError(ErrNotFound, errors.New("no such status page"))
		}
		return err
	})
	if isUniqueViolation(err) {
		return p, kindError(ErrConflict, errors.New("another status page has that address or domain"))
	}
	if err != nil {
		return p, err
	}
	return s.GetStatusPage(ctx, p.ID, "", "")
}

// DeleteStatusPage implements Store.
func (s *PostgresStore) DeleteStatusPage(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM status_pages WHERE id = $1", id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, errors.New("no such status page"))
	}
	return nil
}

// StatusDomains implements Store: the domains of every status page.
func (s *PostgresStore) StatusDomains(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, "SELECT domain FROM status_pages WHERE domain IS NOT NULL ORDER BY domain")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// BumpAllGenerations implements Store: every node fetches its desired state
// again.
func (s *PostgresStore) BumpAllGenerations(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, "UPDATE nodes SET generation = generation + 1 RETURNING id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Incidents.

// OpenIncident implements Store. An auto incident is opened at most once
// per check while it stays open; ok is false when one was already open.
func (s *PostgresStore) OpenIncident(ctx context.Context, in Incident, first IncidentUpdate) (Incident, bool, error) {
	var check, page any
	if in.CheckID > 0 {
		check = in.CheckID
	}
	if in.PageID > 0 {
		page = in.PageID
	}
	var id int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx,
			`INSERT INTO incidents (check_id, page_id, title, status, impact, auto, started_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
			 ON CONFLICT (check_id) WHERE auto AND resolved_at IS NULL DO NOTHING RETURNING id`,
			check, page, clip(in.Title, 200), in.Status, in.Impact, in.Auto, in.StartedAt).Scan(&id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO incident_updates (incident_id, status, message, by_name, created_at) VALUES ($1, $2, $3, $4, $5)",
			id, in.Status, clip(first.Message, 4000), first.By, in.StartedAt)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return in, false, nil
	}
	if err != nil {
		return in, false, err
	}
	got, err := s.GetIncident(ctx, id)
	return got, true, err
}

// UpdateIncident implements Store: a new update, which resolves the
// incident when its status is resolved.
func (s *PostgresStore) UpdateIncident(ctx context.Context, id int64, u IncidentUpdate) (Incident, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE incidents SET status = $2, resolved_at = CASE WHEN $2 = 'resolved' THEN $3::timestamptz ELSE NULL END
			 WHERE id = $1 AND resolved_at IS NULL`, id, u.Status, u.CreatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			_ = tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM incidents WHERE id = $1)", id).Scan(&exists)
			if exists {
				return kindError(ErrConflict, fmt.Errorf("incident #%d is resolved", id))
			}
			return kindError(ErrNotFound, fmt.Errorf("no incident #%d", id))
		}
		_, err = tx.Exec(ctx, "INSERT INTO incident_updates (incident_id, status, message, by_name, created_at) VALUES ($1, $2, $3, $4, $5)",
			id, u.Status, clip(u.Message, 4000), u.By, u.CreatedAt)
		return err
	})
	if err != nil {
		return Incident{}, err
	}
	return s.GetIncident(ctx, id)
}

// OpenAutoIncident implements Store: a check's open auto incident.
func (s *PostgresStore) OpenAutoIncident(ctx context.Context, checkID int64) (Incident, error) {
	var id int64
	err := s.pool.QueryRow(ctx, "SELECT id FROM incidents WHERE check_id = $1 AND auto AND resolved_at IS NULL", checkID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Incident{}, kindError(ErrNotFound, errors.New("no open incident"))
	}
	if err != nil {
		return Incident{}, err
	}
	return s.GetIncident(ctx, id)
}

const incidentCols = "id, coalesce(check_id, 0), coalesce(page_id, 0), title, status, impact, auto, started_at, resolved_at"

// GetIncident implements Store.
func (s *PostgresStore) GetIncident(ctx context.Context, id int64) (Incident, error) {
	list, err := s.incidents(ctx, "WHERE id = $1", id)
	if err != nil {
		return Incident{}, err
	}
	if len(list) == 0 {
		return Incident{}, kindError(ErrNotFound, fmt.Errorf("no incident #%d", id))
	}
	return list[0], nil
}

// ListIncidents implements Store, newest first.
func (s *PostgresStore) ListIncidents(ctx context.Context, f IncidentFilter) ([]Incident, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if f.All {
		return s.incidents(ctx, "WHERE (resolved_at IS NULL OR started_at >= $1) ORDER BY started_at DESC LIMIT "+fmt.Sprint(limit), f.Since)
	}
	return s.incidents(ctx, `WHERE (check_id = ANY($1) OR (page_id = $2 AND $2 > 0)) AND (resolved_at IS NULL OR started_at >= $3)
		ORDER BY started_at DESC LIMIT `+fmt.Sprint(limit), f.CheckIDs, f.PageID, f.Since)
}

func (s *PostgresStore) incidents(ctx context.Context, where string, args ...any) ([]Incident, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+incidentCols+" FROM incidents "+where, args...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Incident, error) {
		var in Incident
		err := r.Scan(&in.ID, &in.CheckID, &in.PageID, &in.Title, &in.Status, &in.Impact, &in.Auto, &in.StartedAt, &in.ResolvedAt)
		in.Updates = []IncidentUpdate{}
		return in, err
	})
	if err != nil || len(list) == 0 {
		return list, err
	}
	ids := make([]int64, len(list))
	at := map[int64]int{}
	for i, in := range list {
		ids[i], at[in.ID] = in.ID, i
	}
	rows, err = s.pool.Query(ctx,
		"SELECT incident_id, id, status, message, by_name, created_at FROM incident_updates WHERE incident_id = ANY($1) ORDER BY created_at DESC, id DESC", ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var iid int64
		var u IncidentUpdate
		if err := rows.Scan(&iid, &u.ID, &u.Status, &u.Message, &u.By, &u.CreatedAt); err != nil {
			return nil, err
		}
		list[at[iid]].Updates = append(list[at[iid]].Updates, u)
	}
	return list, rows.Err()
}
