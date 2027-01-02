package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Known holes in the images services run. See docs/adr/0107-image-scanning.md.

// ScanSettings say whether images are looked at, and what stops a deploy.
type ScanSettings struct {
	Enabled bool `json:"enabled"`
	// StopAt is the least severity that stops a deployment when the hole
	// has a fix: critical, high, or empty for never.
	StopAt string `json:"stop_at"`
}

// Severities of holes, as the scanner's are read.
const (
	SeverityCritical = "critical"
	SeverityHigh     = "high"
	SeverityMedium   = "medium"
	SeverityLow      = "low"
	SeverityUnknown  = "unknown"
)

// ScanGate is what a deploy's look at its image came to.
type ScanGate string

const (
	ScanWaiting ScanGate = "waiting"
	ScanPassed  ScanGate = "passed"
	ScanStopped ScanGate = "stopped"
	// ScanSkipped: the look could not be had, so it did not count.
	ScanSkipped ScanGate = "skipped"
)

// Hole is one known hole in an image.
type Hole struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	URL      string `json:"url,omitempty"`
	// About is the start of its published description.
	About string `json:"about,omitempty"`
	// Attacked: it is known to be used in attacks.
	Attacked bool          `json:"attacked,omitempty"`
	Packages []HolePackage `json:"packages"`
	// Stops: it stops a deployment, as the settings are now.
	Stops bool `json:"stops,omitempty"`
	// Accepted: someone chose to live with it, for this service.
	Accepted bool `json:"accepted,omitempty"`
}

// HolePackage is a package of the image that has a hole.
type HolePackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// FixedIn is the version without the hole, empty while there is none.
	FixedIn string `json:"fixed_in,omitempty"`
	Kind    string `json:"kind,omitempty"`
}

// Fixable reports whether a package that has the hole has a version without.
func (h Hole) Fixable() bool {
	return slices.ContainsFunc(h.Packages, func(p HolePackage) bool { return p.FixedIn != "" })
}

// Stops reports whether the hole stops a deploy.
func (s ScanSettings) Stops(h Hole) bool {
	if h.Accepted || !h.Fixable() {
		return false
	}
	switch s.StopAt {
	case SeverityCritical:
		return h.Severity == SeverityCritical
	case SeverityHigh:
		return h.Severity == SeverityCritical || h.Severity == SeverityHigh
	}
	return false
}

// HoleCounts are how many holes there are, without the accepted ones.
type HoleCounts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
	Unknown  int `json:"unknown"`
	// CriticalFixable and HighFixable are those of the first two that have a fix.
	CriticalFixable int `json:"critical_fixable"`
	HighFixable     int `json:"high_fixable"`
	Attacked        int `json:"attacked"`
	Accepted        int `json:"accepted"`
}

// CountHoles counts holes.
func CountHoles(holes []Hole) HoleCounts {
	var c HoleCounts
	for _, h := range holes {
		if h.Accepted {
			c.Accepted++
			continue
		}
		if h.Attacked {
			c.Attacked++
		}
		switch h.Severity {
		case SeverityCritical:
			c.Critical++
			if h.Fixable() {
				c.CriticalFixable++
			}
		case SeverityHigh:
			c.High++
			if h.Fixable() {
				c.HighFixable++
			}
		case SeverityMedium:
			c.Medium++
		case SeverityLow:
			c.Low++
		default:
			c.Unknown++
		}
	}
	return c
}

// ScanSummary is what a look at a deploy's image found, without the holes.
type ScanSummary struct {
	Deploy int    `json:"deploy"`
	Image  string `json:"image"`
	// ScannedAt is missing until a look succeeds.
	ScannedAt *time.Time `json:"scanned_at,omitempty"`
	TriedAt   time.Time  `json:"tried_at"`
	Counts    HoleCounts `json:"counts"`
	// Error says why the last look failed, if it did.
	Error string `json:"error,omitempty"`
}

// ImageScan is what a look at a deploy's image found.
type ImageScan struct {
	ScanSummary
	ImageID string `json:"-"`
	Holes   []Hole `json:"holes"`
	// Total is how many there are in all: Holes leaves out the least of
	// very many.
	Total       int        `json:"total"`
	ListBuiltAt *time.Time `json:"list_built_at,omitempty"`
}

// ServiceScan is the newest look at a service's image.
type ServiceScan struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Service     string `json:"service"`
	ScanSummary
}

// keepScans is how many deploys of a service keep what was found.
const keepScans = 10

// ScanSettings implements Store.
func (s *PostgresStore) ScanSettings(ctx context.Context) (ScanSettings, error) {
	var out ScanSettings
	err := s.pool.QueryRow(ctx, "SELECT enabled, stop_at FROM image_scan_settings").Scan(&out.Enabled, &out.StopAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	return out, err
}

// SetScanSettings implements Store.
func (s *PostgresStore) SetScanSettings(ctx context.Context, in ScanSettings, now time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO image_scan_settings (enabled, stop_at, updated_at) VALUES ($1, $2, $3)
		ON CONFLICT (singleton) DO UPDATE SET enabled = $1, stop_at = $2, updated_at = $3`, in.Enabled, in.StopAt, now)
	return err
}

// scanGateColumn is a new deploy's scan: it waits for a look when one may
// stop it, unless its image is the one that last ran, or DokForge made it to
// go back. Of a website without a container nothing runs, so none has to be
// looked at, nor does one say anything about the image. $1 is the service, $2 the spec, and automatic a parameter.
func scanGateColumn(automatic string) string {
	return `CASE WHEN NOT ` + automatic + `::boolean AND coalesce($2::jsonb->>'image', '') <> ''
		AND NOT $2::jsonb ? 'site'
		AND EXISTS (SELECT 1 FROM image_scan_settings WHERE enabled AND stop_at <> '')
		AND EXISTS (SELECT 1 FROM services WHERE id = $1 AND database IS NULL)
		AND NOT EXISTS (SELECT 1 FROM deploys o WHERE o.service_id = $1 AND o.status = 'succeeded'
		    AND NOT o.spec ? 'site'
		    AND o.spec->>'image' = $2::jsonb->>'image'
		    AND o.spec->>'digest' IS NOT DISTINCT FROM $2::jsonb->>'digest')
		THEN 'waiting' ELSE '' END`
}

// holesColumn counts the known holes in the image a service runs.
const holesColumn = `(SELECT i.counts FROM image_scans i JOIN deploys d ON d.service_id = i.service_id AND d.number = i.deploy
	 WHERE i.service_id = s.id AND d.status = 'succeeded' AND i.scanned_at IS NOT NULL AND NOT d.spec ? 'site'
	   AND EXISTS (SELECT 1 FROM image_scan_settings WHERE enabled)
	 ORDER BY i.deploy DESC LIMIT 1)`

// AwaitsScan reports whether the service's latest deploy waits for a look at
// its image.
func (s Service) AwaitsScan() bool {
	return s.Deploy.Status == DeployPending && s.Deploy.Scan == ScanWaiting
}

// StoppedByScan reports whether a look at its image stopped the service's
// latest deploy.
func (s Service) StoppedByScan() bool { return s.Deploy.Scan == ScanStopped }

// ScanGates implements Store: the services whose pending deploy waits for a
// look at its image, or was stopped by one and has not ended yet.
func (s *PostgresStore) ScanGates(ctx context.Context) ([]Service, error) {
	return s.listServices(ctx, s.pool, "dl.status = 'pending' AND dl.scan IN ('waiting', 'stopped')")
}

// SettleScanGate implements Store.
func (s *PostgresStore) SettleScanGate(ctx context.Context, serviceID string, number int, to ScanGate) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE deploys SET scan = $3
		WHERE service_id = $1 AND number = $2 AND status = 'pending' AND scan = 'waiting'`, serviceID, number, string(to))
	return err == nil && tag.RowsAffected() == 1, err
}

// DueScans implements Store: the services that run an image nobody looked at
// since done, or since failed if that look failed, the longest ago first.
func (s *PostgresStore) DueScans(ctx context.Context, done, failed time.Time) ([]Service, error) {
	services, err := s.listServices(ctx, s.pool, `dl.status = 'succeeded' AND coalesce(s.spec->>'image', '') <> '' AND NOT s.spec ? 'site'
		AND NOT EXISTS (SELECT 1 FROM image_scans i WHERE i.service_id = s.id AND i.deploy = dl.number
		    AND i.tried_at > CASE WHEN i.error = '' THEN $1::timestamptz ELSE $2::timestamptz END)`, done, failed)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, "SELECT service_id, max(tried_at) FROM image_scans GROUP BY service_id")
	if err != nil {
		return nil, err
	}
	tried := map[string]time.Time{}
	var id string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &at}, func() error { tried[id] = at; return nil }); err != nil {
		return nil, err
	}
	slices.SortStableFunc(services, func(a, b Service) int { return tried[a.ID].Compare(tried[b.ID]) })
	return services, nil
}

const imageScanCols = "deploy, image, image_id, holes, total, counts, list_built_at, scanned_at, tried_at, error"

func scanImageScan(row pgx.Row) (ImageScan, error) {
	var i ImageScan
	var holes, counts []byte
	err := row.Scan(&i.Deploy, &i.Image, &i.ImageID, &holes, &i.Total, &counts, &i.ListBuiltAt, &i.ScannedAt, &i.TriedAt, &i.Error)
	if err != nil {
		return i, err
	}
	if err := json.Unmarshal(counts, &i.Counts); err != nil {
		return i, err
	}
	return i, json.Unmarshal(holes, &i.Holes)
}

// LastImageScan implements Store: the newest look at a service's image that
// succeeded.
func (s *PostgresStore) LastImageScan(ctx context.Context, serviceID string) (ImageScan, error) {
	i, err := scanImageScan(s.pool.QueryRow(ctx, "SELECT "+imageScanCols+` FROM image_scans
		WHERE service_id = $1 AND scanned_at IS NOT NULL ORDER BY scanned_at DESC, deploy DESC LIMIT 1`, serviceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return i, kindError(ErrNotFound, errors.New("no image was scanned yet"))
	}
	return i, err
}

// SaveImageScan implements Store: with an error it says only that the look
// failed. It returns the scan as saved, with the accepted holes marked.
func (s *PostgresStore) SaveImageScan(ctx context.Context, serviceID string, i ImageScan) (ImageScan, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Whoever accepts a hole meanwhile waits, and counts again after.
		if _, err := tx.Exec(ctx, "SELECT 1 FROM services WHERE id = $1 FOR UPDATE", serviceID); err != nil {
			return err
		}
		if i.Error != "" {
			_, err := tx.Exec(ctx, `INSERT INTO image_scans (service_id, deploy, image, tried_at, error) VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (service_id, deploy) DO UPDATE SET tried_at = $4, error = $5`, serviceID, i.Deploy, i.Image, i.TriedAt, i.Error)
			return err
		}
		accepted, err := acceptedHoles(ctx, tx, serviceID)
		if err != nil {
			return err
		}
		i.mark(accepted)
		holes, err := json.Marshal(holesOrNone(i.Holes))
		if err != nil {
			return err
		}
		counts, err := json.Marshal(i.Counts)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO image_scans (service_id, `+imageScanCols+`)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, '')
			ON CONFLICT (service_id, deploy) DO UPDATE SET image = $3, image_id = $4, holes = $5, total = $6, counts = $7,
				list_built_at = $8, scanned_at = $9, tried_at = $10, error = ''`,
			serviceID, i.Deploy, i.Image, i.ImageID, holes, i.Total, counts, i.ListBuiltAt, i.ScannedAt, i.TriedAt); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM image_scans WHERE service_id = $1 AND deploy NOT IN
			(SELECT deploy FROM image_scans WHERE service_id = $1 ORDER BY deploy DESC LIMIT $2)`, serviceID, keepScans)
		return err
	})
	return i, err
}

func holesOrNone(h []Hole) []Hole {
	if h == nil {
		return []Hole{}
	}
	return h
}

// mark says which holes are accepted, and counts them anew.
func (i *ImageScan) mark(accepted map[string]bool) {
	for n := range i.Holes {
		i.Holes[n].Accepted = accepted[i.Holes[n].ID]
	}
	i.Counts = CountHoles(i.Holes)
}

func acceptedHoles(ctx context.Context, tx pgx.Tx, serviceID string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, "SELECT hole FROM accepted_holes WHERE service_id = $1", serviceID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}

// ImageScan implements Store: what was found in the image of a deploy, or of
// the newest one that ran and was looked at if deploy is 0.
func (s *PostgresStore) ImageScan(ctx context.Context, project, env, name string, deploy int) (ImageScan, error) {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return ImageScan{}, err
	}
	i, err := scanImageScan(s.pool.QueryRow(ctx, "SELECT "+imageScanCols+` FROM image_scans
		WHERE service_id = $1 AND CASE WHEN $2 = 0 THEN deploy IN (SELECT number FROM deploys WHERE service_id = $1 AND status = 'succeeded')
		                          ELSE deploy = $2 END ORDER BY deploy DESC LIMIT 1`, id, deploy))
	if errors.Is(err, pgx.ErrNoRows) {
		return i, kindError(ErrNotFound, fmt.Errorf("the image of %s was not scanned", name))
	}
	return i, err
}

// AcceptHoles implements Store.
func (s *PostgresStore) AcceptHoles(ctx context.Context, project, env, name string, holes []string, accept bool, now time.Time) error {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT 1 FROM services WHERE id = $1 FOR UPDATE", id); err != nil {
			return err
		}
		sql := "DELETE FROM accepted_holes WHERE service_id = $1 AND hole = ANY($2)"
		args := []any{id, holes}
		if accept {
			sql = `INSERT INTO accepted_holes (service_id, hole, accepted_by, accepted_at)
				SELECT DISTINCT $1, h, $3, $4::timestamptz FROM unnest($2::text[]) h ON CONFLICT DO NOTHING`
			args = append(args, ActorFrom(ctx).Name, now)
		}
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return err
		}
		accepted, err := acceptedHoles(ctx, tx, id)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT "+imageScanCols+" FROM image_scans WHERE service_id = $1 AND scanned_at IS NOT NULL", id)
		if err != nil {
			return err
		}
		scans, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ImageScan, error) { return scanImageScan(row) })
		if err != nil {
			return err
		}
		for _, i := range scans {
			i.mark(accepted)
			holes, err := json.Marshal(holesOrNone(i.Holes))
			if err != nil {
				return err
			}
			counts, err := json.Marshal(i.Counts)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE image_scans SET holes = $3, counts = $4 WHERE service_id = $1 AND deploy = $2", id, i.Deploy, holes, counts); err != nil {
				return err
			}
		}
		return nil
	})
}

// ImageScans implements Store: the newest look at the image each service runs.
func (s *PostgresStore) ImageScans(ctx context.Context) ([]ServiceScan, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (p.name, e.name, s.name) p.name, e.name, s.name,
			i.deploy, i.image, i.scanned_at, i.tried_at, i.counts, i.error
		FROM image_scans i JOIN deploys d ON d.service_id = i.service_id AND d.number = i.deploy AND d.status = 'succeeded'
		JOIN services s ON s.id = i.service_id JOIN environments e ON e.id = s.environment_id JOIN projects p ON p.id = s.project_id
		ORDER BY p.name, e.name, s.name, i.deploy DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ServiceScan, error) {
		var o ServiceScan
		var counts []byte
		if err := row.Scan(&o.Project, &o.Environment, &o.Service, &o.Deploy, &o.Image, &o.ScannedAt, &o.TriedAt, &counts, &o.Error); err != nil {
			return o, err
		}
		return o, json.Unmarshal(counts, &o.Counts)
	})
}
