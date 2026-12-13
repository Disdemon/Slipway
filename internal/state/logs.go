package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Stored logs and log drains. See docs/adr/0051-stored-logs.md.

// Limits on the log settings.
const (
	MaxLogRetentionDays = 90
	MinLogMB            = 100
	MaxLogMB            = 100 * 1024
	MaxLogDrains        = 10
)

// LogSettings is how every server stores its workloads' logs.
type LogSettings struct {
	RetentionDays int `json:"retention_days"`
	// MaxMB is the most disk stored logs take on one server.
	MaxMB    int  `json:"max_mb"`
	HTTPLogs bool `json:"http_logs"`
}

// DefaultLogSettings are the settings until they are changed.
func DefaultLogSettings() LogSettings {
	return LogSettings{RetentionDays: 7, MaxMB: 1024, HTTPLogs: true}
}

// Check reports whether the settings can be used.
func (l LogSettings) Check() error {
	if l.RetentionDays < 1 || l.RetentionDays > MaxLogRetentionDays {
		return fmt.Errorf("keep logs for 1 to %d days", MaxLogRetentionDays)
	}
	if l.MaxMB < MinLogMB || l.MaxMB > MaxLogMB {
		return fmt.Errorf("stored logs take %d to %d MB on a server", MinLogMB, MaxLogMB)
	}
	return nil
}

// LogDrain is an HTTP endpoint new log lines are posted to.
type LogDrain struct {
	ID      string
	Name    string
	URL     string
	Headers map[string]string
	// Format is "ndjson" or "json".
	Format string
	// App and HTTP choose the lines: containers' output, request logs.
	App, HTTP bool
	// Projects whose lines it gets; empty means every project.
	Projects  []string
	CreatedAt time.Time
}

// LogSettings implements Store.
func (s *PostgresStore) LogSettings(ctx context.Context) (LogSettings, error) {
	l := DefaultLogSettings()
	err := s.pool.QueryRow(ctx, "SELECT retention_days, max_mb, http_logs FROM log_settings").
		Scan(&l.RetentionDays, &l.MaxMB, &l.HTTPLogs)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultLogSettings(), nil
	}
	return l, err
}

// SaveLogSettings implements Store.
func (s *PostgresStore) SaveLogSettings(ctx context.Context, l LogSettings, now time.Time) error {
	if err := l.Check(); err != nil {
		return kindError(ErrInvalid, err)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO log_settings (retention_days, max_mb, http_logs, updated_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (singleton) DO UPDATE SET retention_days = EXCLUDED.retention_days, max_mb = EXCLUDED.max_mb,
		  http_logs = EXCLUDED.http_logs, updated_at = EXCLUDED.updated_at`,
		l.RetentionDays, l.MaxMB, l.HTTPLogs, now)
	return err
}

// CreateLogDrain implements Store; ErrConflict past MaxLogDrains.
func (s *PostgresStore) CreateLogDrain(ctx context.Context, d LogDrain, now time.Time) (LogDrain, error) {
	d.ID, d.CreatedAt = newID("drain"), now
	if d.Headers == nil {
		d.Headers = map[string]string{}
	}
	if d.Projects == nil {
		d.Projects = []string{}
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE log_drains IN EXCLUSIVE MODE"); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM log_drains").Scan(&n); err != nil {
			return err
		}
		if n >= MaxLogDrains {
			return kindError(ErrConflict, fmt.Errorf("there are already %d log drains", n))
		}
		raw, err := json.Marshal(d.Headers)
		if err != nil {
			return err
		}
		url, headers := d.URL, string(raw)
		if err := s.keys.sealStrings(settingsScope, labelDrainURL, &url, labelDrainHeaders, &headers); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO log_drains (id, name, url, headers, format, app, http, projects, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			d.ID, d.Name, url, headers, d.Format, d.App, d.HTTP, d.Projects, d.CreatedAt)
		return err
	})
	return d, err
}

// ListLogDrains implements Store.
func (s *PostgresStore) ListLogDrains(ctx context.Context) ([]LogDrain, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, url, headers, format, app, http, projects, created_at
		FROM log_drains ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogDrain{}
	for rows.Next() {
		var d LogDrain
		var headers string
		if err := rows.Scan(&d.ID, &d.Name, &d.URL, &headers, &d.Format, &d.App, &d.HTTP, &d.Projects, &d.CreatedAt); err != nil {
			return nil, err
		}
		if err := s.keys.openStrings(settingsScope, labelDrainURL, &d.URL, labelDrainHeaders, &headers); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(headers), &d.Headers); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DeleteLogDrain implements Store.
func (s *PostgresStore) DeleteLogDrain(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM log_drains WHERE id = $1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no log drain %q", id))
	}
	return err
}
