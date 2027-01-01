package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/workload"
)

// Restore drills and Postgres point-in-time recovery. See
// docs/adr/0042-restore-drills-and-pitr.md.

// Drill schedules.
const (
	DrillDaily  = "daily"
	DrillWeekly = "weekly"
	DrillOff    = "off"
)

// DefaultDrillAt is when drills run, in UTC, when not said.
const DefaultDrillAt = "04:00"

// maxCheck bounds a drill's check.
const maxCheck = 2000

// DrillSettings is how a database's restore drills run.
type DrillSettings struct {
	// Schedule is daily, weekly or off; empty means daily.
	Schedule string `json:"schedule,omitempty"`
	// At is when, as HH:MM in UTC; empty means DefaultDrillAt.
	At string `json:"at,omitempty"`
	// Check, if set, runs on the restored copy: SQL for Postgres, MySQL and
	// MariaDB, a mongosh expression for MongoDB, a command for Redis. It
	// passes when it returns true or a number above 0.
	Check string `json:"check,omitempty"`
}

// Normalized checks the settings and fills in the defaults.
func (d DrillSettings) Normalized() (DrillSettings, error) {
	d.Schedule = strings.ToLower(strings.TrimSpace(d.Schedule))
	switch d.Schedule {
	case "":
		d.Schedule = DrillDaily
	case DrillDaily, DrillWeekly, DrillOff:
	default:
		return d, fmt.Errorf("drill schedule %q is not daily, weekly or off", d.Schedule)
	}
	d.At = strings.TrimSpace(d.At)
	if d.At == "" {
		d.At = DefaultDrillAt
	}
	t, err := time.Parse("15:04", d.At)
	if err != nil {
		return d, fmt.Errorf("drill time %q must be HH:MM in UTC, such as 04:00", d.At)
	}
	d.At = t.Format("15:04")
	d.Check = strings.TrimSpace(d.Check)
	switch {
	case len(d.Check) > maxCheck:
		return d, fmt.Errorf("a drill's check is at most %d characters", maxCheck)
	case strings.ContainsRune(d.Check, 0):
		return d, errors.New("a drill's check cannot hold a NUL character")
	}
	return d, nil
}

// DrillSettings returns how the database's drills run, defaults filled in.
func (svc Service) DrillSettings() DrillSettings {
	d := DrillSettings{}
	if svc.Drill != nil {
		d = *svc.Drill
	}
	d, _ = d.Normalized()
	return d
}

// DrillSummary is a database's newest finished drill.
type DrillSummary struct {
	Number     int          `json:"number"`
	Status     BackupStatus `json:"status"`
	FinishedAt *time.Time   `json:"finished_at,omitempty"`
	// Backup is the backup it restored.
	Backup  int    `json:"backup"`
	Message string `json:"message,omitempty"`
	// Verified is when a drill last passed, which may be before this one.
	Verified *time.Time `json:"verified,omitempty"`
}

// PITR keeps, in days, when not said, and at most.
const (
	DefaultPITRKeep = 7
	maxPITRKeep     = 35
)

// PITRSettings is a Postgres database's point-in-time recovery.
type PITRSettings struct {
	// Keep is how many days back it can recover to; 0 means DefaultPITRKeep.
	Keep int `json:"keep"`
}

// Normalized checks the settings and fills in the default.
func (p PITRSettings) Normalized() (PITRSettings, error) {
	switch {
	case p.Keep == 0:
		p.Keep = DefaultPITRKeep
	case p.Keep < 1 || p.Keep > maxPITRKeep:
		return p, fmt.Errorf("point-in-time recovery keeps between 1 and %d days", maxPITRKeep)
	}
	return p, nil
}

// PITRKeep is how many days of log and base backups a database keeps: its
// setting, or the default once it is off, so what is left expires.
func (svc Service) PITRKeep() int {
	if svc.PITR != nil && svc.PITR.Keep > 0 {
		return svc.PITR.Keep
	}
	return DefaultPITRKeep
}

// RestoredFrom is set on a database a point-in-time restore made.
type RestoredFrom struct {
	// ServiceID and Service are the database it was restored from, which
	// is in the same environment.
	ServiceID string `json:"service_id"`
	Service   string `json:"service"`
	// Target is the time it was restored to; nil for the newest the log
	// had.
	Target *time.Time `json:"target,omitempty"`
	// Base is the source's base backup it started from.
	Base int `json:"base"`
	// Ready is set once its data is in place; until then it does not run.
	Ready bool `json:"ready"`
	// SwitchedAt is when the services that used the source were pointed
	// at it.
	SwitchedAt *time.Time `json:"switched_at,omitempty"`
}

// Restoring reports whether the service waits for a point-in-time restore
// to fill its volume, and so must not run yet.
func (svc Service) Restoring() bool { return svc.RestoredFrom != nil && !svc.RestoredFrom.Ready }

// WAL spool: where Postgres copies each segment it archives, in a volume of
// its own, for the node to upload.
const (
	WALSpool = "/slipway-wal"
	// walSpoolMB is how big the spool may grow before archiving waits,
	// so a bucket that is down does not fill the disk with copies.
	walSpoolMB = 5120
)

// archiveTimeout is the longest Postgres waits to archive what it wrote:
// the most a point-in-time restore can miss.
const archiveTimeout = time.Minute

// WALVolumeName is the spool volume of a database named name.
func WALVolumeName(name string) string { return name + "-wal" }

// archiveCommand copies a segment into the spool, through a temporary name
// so the node never uploads half of one. A segment already there with the
// same bytes is archived; Postgres retries one that failed.
var archiveCommand = fmt.Sprintf(`if [ -f %[1]s/%%f ]; then cmp -s %%p %[1]s/%%f; else [ "$(du -sm %[1]s | cut -f1)" -lt %[2]d ] && cp %%p %[1]s/.%%f.tmp && mv %[1]s/.%%f.tmp %[1]s/%%f; fi`, WALSpool, walSpoolMB)

// pitrFlags are the settings Postgres runs with for point-in-time recovery.
func pitrFlags() []string {
	return []string{"-c", "wal_level=replica", "-c", "archive_mode=on", "-c", fmt.Sprintf("archive_timeout=%d", int(archiveTimeout.Seconds())),
		"-c", "archive_command=" + archiveCommand}
}

// shellQuote quotes s for sh.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// withPITR runs a Postgres database with point-in-time recovery on: its
// spool volume, and archiving into it. Turning it on or off restarts the
// database.
func (svc Service) withPITR(w workload.Spec) workload.Spec {
	if svc.PITR == nil || svc.Database == nil || svc.Database.Engine != EnginePostgres {
		return w
	}
	w.Volumes = append(slices.Clone(w.Volumes), workload.Volume{
		Name: environmentPrefix(svc.Project, svc.Environment) + "-" + walVolume(svc.Name, svc.dataVolume()), Path: WALSpool,
	})
	var flags []string
	for _, f := range pitrFlags() {
		flags = append(flags, shellQuote(f))
	}
	// The spool is Docker's new volume, owned by root: Postgres must own it.
	prep := fmt.Sprintf("chown postgres:postgres %s && chmod 700 %s\n", WALSpool, WALSpool)
	if len(w.Command) == 3 && w.Command[0] == "sh" && w.Command[1] == "-c" {
		// Public access starts Postgres from a script whose last line runs
		// it: the flags go on the end.
		w.Command = []string{"sh", "-c", prep + w.Command[2] + " " + strings.Join(flags, " ")}
		return w
	}
	w.Command = []string{"sh", "-c", prep + "exec docker-entrypoint.sh postgres " + strings.Join(flags, " ")}
	return w
}

// PITRDataDir is where a Postgres version's data directory is inside its
// volume: the volume itself, or from 18 a directory per major version.
func PITRDataDir(version string) string {
	if major(version) >= 18 {
		return fmt.Sprintf("%d/docker", major(version))
	}
	return ""
}

// segmentRe matches what the node may upload from a spool: segments, the
// timeline histories a promotion writes, and backup history files.
var segmentRe = regexp.MustCompile(`^([0-9A-F]{24}(\.partial|\.[0-9A-F]{8}\.backup)?|[0-9A-F]{8}\.history)$`)

// ValidSegment reports whether name can be a file in a WAL spool.
func ValidSegment(name string) bool { return segmentRe.MatchString(name) }

// WALSegment is a segment shipped to the bucket.
type WALSegment struct {
	Name       string    `json:"name"`
	Key        string    `json:"-"`
	Size       int64     `json:"size"`
	ArchivedAt time.Time `json:"archived_at"`
}

// WALKey is where a database's segment goes in the bucket.
func WALKey(svc Service, name string) string {
	return fmt.Sprintf("%s/%s/%s/wal/%s.gz", svc.Project, environmentName(svc.Environment), svc.Name, name)
}

// WALReport is what a node said about a database's spool.
type WALReport struct {
	Shipped       []WALSegment
	Pending       int
	OldestPending *time.Time
	Error         string
}

// PITRStatus is how a database's point-in-time recovery stands.
type PITRStatus struct {
	// From and Until bound the times it can recover to; nil when it cannot
	// recover yet.
	From  *time.Time `json:"from,omitempty"`
	Until *time.Time `json:"until,omitempty"`
	// Pending segments wait in the spool; the oldest since OldestPending.
	Pending       int        `json:"pending"`
	OldestPending *time.Time `json:"oldest_pending,omitempty"`
	Error         string     `json:"error,omitempty"`
	ReportedAt    *time.Time `json:"reported_at,omitempty"`
	// Segments and Bytes are what the bucket holds of the log; LastShipped
	// is the newest segment's time.
	Segments    int        `json:"segments"`
	Bytes       int64      `json:"bytes"`
	LastShipped *time.Time `json:"last_shipped,omitempty"`
	// LastBase is the newest base backup, finished or not.
	LastBase *Backup `json:"last_base,omitempty"`
}

// SetDrill implements Store.
func (s *PostgresStore) SetDrill(ctx context.Context, project, env, name string, d DrillSettings, now time.Time) (Service, error) {
	d, err := d.Normalized()
	if err != nil {
		return Service{}, kindError(ErrInvalid, err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return Service{}, err
	}
	var svc Service
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		if cur.Database == nil || cur.Database.KeepsFiles() {
			return kindError(ErrInvalid, fmt.Errorf("%s is not a database; drills restore database backups", cur.Label()))
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET drill = $2, updated_at = $3 WHERE id = $1", cur.ID, raw, now); err != nil {
			return err
		}
		svc, err = s.getService(ctx, tx, project, environmentName(env), name, false)
		return err
	})
	return svc, err
}

// SetPITR implements Store. Nil turns it off. The database restarts with
// archiving on or off.
func (s *PostgresStore) SetPITR(ctx context.Context, project, env, name string, p *PITRSettings, now time.Time) (Service, Change, error) {
	var raw []byte
	if p != nil {
		n, err := p.Normalized()
		if err != nil {
			return Service{}, Change{}, kindError(ErrInvalid, err)
		}
		if raw, err = json.Marshal(n); err != nil {
			return Service{}, Change{}, err
		}
	}
	var svc Service
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		switch {
		case cur.Database == nil || cur.Database.Engine != EnginePostgres:
			return kindError(ErrInvalid, fmt.Errorf("%s is not a Postgres database; point-in-time recovery is for Postgres", cur.Label()))
		case cur.ActiveUpgrade() != nil:
			return notUpgrading(cur)
		case cur.Preview && p != nil:
			return kindError(ErrInvalid, errors.New("a preview's databases are thrown away with it; they do not get point-in-time recovery"))
		case p != nil && cur.Failover.Active():
			return errNotAlone(cur, "point-in-time recovery")
		case p != nil && cur.Replicas > 1:
			return kindError(ErrInvalid, errors.New("a database runs one replica"))
		}
		if p != nil {
			var storage bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM backup_storage)").Scan(&storage); err != nil {
				return err
			}
			if !storage {
				return kindError(ErrInvalid, errors.New("no backup storage is set; set it in Settings or with slip backups storage"))
			}
		}
		was := cur.PITR != nil
		if _, err := tx.Exec(ctx, "UPDATE services SET pitr = $2, updated_at = $3 WHERE id = $1", cur.ID, raw, now); err != nil {
			return err
		}
		if was != (p != nil) {
			change.Nodes = appendPlacementNodes(change.Nodes, cur)
		}
		if svc, err = s.getService(ctx, tx, project, environmentName(env), name, false); err != nil {
			return err
		}
		if p != nil && !was {
			e, err := lookupEnvironment(ctx, tx, project, env)
			if err != nil {
				return err
			}
			if err := s.checkNamesFree(ctx, tx, e.id, svc); err != nil {
				return err
			}
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}

// drillDue reports whether a database's scheduled drill is due at now: in
// the hour after its time of day, once a day or a week.
func drillDue(d DrillSettings, last *time.Time, now time.Time) bool {
	if d.Schedule == DrillOff {
		return false
	}
	at, err := time.Parse("15:04", d.At)
	if err != nil {
		return false
	}
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), at.Hour(), at.Minute(), 0, 0, time.UTC)
	if now.Before(start) {
		start = start.AddDate(0, 0, -1)
	}
	if now.Sub(start) >= time.Hour {
		return false
	}
	gap := 20 * time.Hour
	if d.Schedule == DrillWeekly {
		gap = 6*24*time.Hour + 20*time.Hour
	}
	return last == nil || now.Sub(*last) >= gap
}

// DueDrills implements Store: the databases whose drill is due, which have a
// finished backup, run on a node and are not busy.
func (s *PostgresStore) DueDrills(ctx context.Context, now time.Time) ([]Service, error) {
	services, err := s.listServices(ctx, s.pool,
		`s.database IS NOT NULL AND s.node_id IS NOT NULL AND (s.restored_from IS NULL OR (s.restored_from->>'ready')::boolean)
		 AND coalesce(s.drill->>'schedule', '') <> 'off'
		 AND EXISTS (SELECT 1 FROM backups b WHERE b.service_id = s.id AND b.kind = 'backup' AND b.status = 'succeeded')
		 AND NOT EXISTS (SELECT 1 FROM backups b WHERE b.service_id = s.id AND b.status IN ('queued', 'running'))
		 AND `+notMoving)
	if err != nil {
		return nil, err
	}
	var due []Service
	for _, svc := range services {
		var last *time.Time
		if err := s.pool.QueryRow(ctx,
			"SELECT max(created_at) FROM backups WHERE service_id = $1 AND kind = 'drill' AND trigger = 'schedule'",
			svc.ID).Scan(&last); err != nil {
			return nil, err
		}
		if !svc.Database.KeepsFiles() && drillDue(svc.DrillSettings(), last, now) {
			due = append(due, svc)
		}
	}
	return due, nil
}

// BaseEvery is how often a database with point-in-time recovery gets a base
// backup, and how long after one fails the next is tried.
const (
	BaseEvery = 24 * time.Hour
	BaseRetry = 15 * time.Minute
)

// DueBaseBackups implements Store: the databases with point-in-time
// recovery on whose newest base backup is a day old, or failed a while ago,
// or which have none.
func (s *PostgresStore) DueBaseBackups(ctx context.Context, now time.Time) ([]Service, error) {
	return s.listServices(ctx, s.pool,
		notMoving+` AND s.pitr IS NOT NULL AND s.node_id IS NOT NULL AND (s.restored_from IS NULL OR (s.restored_from->>'ready')::boolean)
		 AND NOT EXISTS (SELECT 1 FROM backups b WHERE b.service_id = s.id AND b.status IN ('queued', 'running'))
		 AND NOT EXISTS (SELECT 1 FROM backups b WHERE b.service_id = s.id AND b.kind = 'base'
		   AND ((b.status = 'succeeded' AND b.created_at > $1) OR (b.status = 'failed' AND b.created_at > $2)))`,
		now.Add(-BaseEvery), now.Add(-BaseRetry))
}

// PITRService implements Store: a database with point-in-time recovery on
// that a node runs, by its workload.
func (s *PostgresStore) PITRService(ctx context.Context, nodeID, workloadName string) (Service, error) {
	list, err := s.listServices(ctx, s.pool, workloadMatch+" AND s.pitr IS NOT NULL", nodeID, workloadName)
	if err != nil {
		return Service{}, err
	}
	if len(list) == 0 {
		return Service{}, ErrNotFound
	}
	return list[0], nil
}

// RecordWAL implements Store: the segments a node shipped for a database,
// and how its spool stands.
func (s *PostgresStore) RecordWAL(ctx context.Context, serviceID string, r WALReport, now time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, seg := range r.Shipped {
			if _, err := tx.Exec(ctx,
				`INSERT INTO wal_segments (service_id, name, object_key, size, archived_at, created_at) VALUES ($1, $2, $3, $4, $5, $6)
				 ON CONFLICT (service_id, name) DO UPDATE SET size = EXCLUDED.size, archived_at = EXCLUDED.archived_at`,
				serviceID, seg.Name, seg.Key, seg.Size, seg.ArchivedAt, now); err != nil {
				return err
			}
		}
		var caughtUp *time.Time
		if r.Pending == 0 && r.Error == "" {
			caughtUp = &now
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO pitr_status (service_id, pending, oldest_pending, error, caught_up_at, reported_at)
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (service_id) DO UPDATE SET pending = EXCLUDED.pending, oldest_pending = EXCLUDED.oldest_pending,
			   error = EXCLUDED.error, caught_up_at = coalesce(EXCLUDED.caught_up_at, pitr_status.caught_up_at),
			   reported_at = EXCLUDED.reported_at`,
			serviceID, r.Pending, r.OldestPending, r.Error, caughtUp, now)
		return err
	})
}

// GetPITRStatus implements Store.
func (s *PostgresStore) GetPITRStatus(ctx context.Context, serviceID string) (PITRStatus, error) {
	var st PITRStatus
	var caughtUp, lastShipped *time.Time
	err := s.pool.QueryRow(ctx,
		`SELECT coalesce(p.pending, 0), p.oldest_pending, coalesce(p.error, ''), p.caught_up_at, p.reported_at,
		   (SELECT count(*) FROM wal_segments w WHERE w.service_id = $1),
		   (SELECT coalesce(sum(size), 0) FROM wal_segments w WHERE w.service_id = $1),
		   (SELECT max(archived_at) FROM wal_segments w WHERE w.service_id = $1),
		   (SELECT min(b.finished_at) FROM backups b WHERE b.service_id = $1 AND b.kind = 'base' AND b.status = 'succeeded')
		 FROM (SELECT 1) one LEFT JOIN pitr_status p ON p.service_id = $1`, serviceID).
		Scan(&st.Pending, &st.OldestPending, &st.Error, &caughtUp, &st.ReportedAt, &st.Segments, &st.Bytes, &lastShipped, &st.From)
	if err != nil {
		return st, err
	}
	st.LastShipped = lastShipped
	// Everything archived before the spool was last empty is in the bucket,
	// and Postgres archives what it writes within archiveTimeout; with
	// segments waiting, only up to the newest that left.
	st.Until = lastShipped
	if st.Pending == 0 && caughtUp != nil {
		if t := caughtUp.Add(-archiveTimeout); st.Until == nil || t.After(*st.Until) {
			st.Until = &t
		}
	}
	if st.From == nil || st.Until == nil || st.Until.Before(*st.From) {
		st.From, st.Until = nil, nil
	}
	last, err := scanBackup(s.pool.QueryRow(ctx,
		"SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 AND b.kind = 'base' ORDER BY b.number DESC LIMIT 1", serviceID))
	switch {
	case err == nil:
		st.LastBase = &last
	case !errors.Is(err, pgx.ErrNoRows):
		return st, err
	}
	return st, nil
}

// BaseFor implements Store: the newest base backup of a database that had
// finished by target, or the newest of all for no target.
func (s *PostgresStore) BaseFor(ctx context.Context, serviceID string, target *time.Time) (Backup, error) {
	q := "SELECT " + backupCols + " FROM backups b WHERE b.service_id = $1 AND b.kind = 'base' AND b.status = 'succeeded'"
	args := []any{serviceID}
	if target != nil {
		q += " AND b.finished_at <= $2"
		args = append(args, *target)
	}
	b, err := scanBackup(s.pool.QueryRow(ctx, q+" ORDER BY b.finished_at DESC LIMIT 1", args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, kindError(ErrInvalid, errors.New("no base backup had finished by then; pick a later time"))
	}
	return b, err
}

// walMargin covers the clocks of the node and slipd when a base backup does
// not name its first segment, and the log after a target, which recovery
// needs to find the first commit past it.
const (
	walMargin = 10 * time.Minute
	walAfter  = time.Hour
)

// WALForRestore implements Store: the segments a point-in-time restore from
// a base backup replays, oldest first: from the base's first, through an
// hour past the target (or all, for no target). Timeline histories all go.
func (s *PostgresStore) WALForRestore(ctx context.Context, serviceID string, baseNumber int, target *time.Time) ([]WALSegment, error) {
	base, err := scanBackup(s.pool.QueryRow(ctx, "SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 AND b.number = $2 AND b.kind = 'base'",
		serviceID, baseNumber))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, kindError(ErrNotFound, fmt.Errorf("base backup #%d is gone", baseNumber))
	}
	if err != nil {
		return nil, err
	}
	q := `SELECT name, object_key, size, archived_at FROM wal_segments
	      WHERE service_id = $1 AND name NOT LIKE '%.backup' AND (name LIKE '%.history' OR `
	args := []any{serviceID}
	if base.WALStart != "" {
		q += "name >= $2"
		args = append(args, base.WALStart)
	} else {
		q += "archived_at >= $2"
		args = append(args, base.CreatedAt.Add(-walMargin))
	}
	q += ")"
	if target != nil {
		q += fmt.Sprintf(" AND (name LIKE '%%.history' OR archived_at <= $%d)", len(args)+1)
		args = append(args, target.Add(walAfter))
	}
	rows, err := s.pool.Query(ctx, q+" ORDER BY name", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (WALSegment, error) {
		var w WALSegment
		err := row.Scan(&w.Name, &w.Key, &w.Size, &w.ArchivedAt)
		return w, err
	})
}

// ExpiredPITR implements Store: a database's base backups and segments it
// no longer needs to recover keep days back. The newest base backup from
// before then stays, as the start of the oldest times; once point-in-time
// recovery is off, nothing older than keep days stays.
func (s *PostgresStore) ExpiredPITR(ctx context.Context, svc Service, now time.Time) ([]Backup, []WALSegment, error) {
	from := now.AddDate(0, 0, -svc.PITRKeep())
	rows, err := s.pool.Query(ctx,
		"SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 AND b.kind = 'base' AND b.status IN ('succeeded', 'failed') ORDER BY b.number DESC",
		svc.ID)
	if err != nil {
		return nil, nil, err
	}
	bases, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Backup, error) { return scanBackup(row) })
	if err != nil {
		return nil, nil, err
	}
	var old []Backup
	var oldest *Backup // the oldest base kept
	startKept := svc.PITR == nil
	for i := range bases {
		b := bases[i]
		finished := b.FinishedAt != nil && b.FinishedAt.After(from)
		switch {
		case b.Status == BackupFailed && b.CreatedAt.Before(from):
			old = append(old, b)
		case b.Status == BackupFailed:
		case finished:
			oldest = &bases[i]
		case !startKept:
			startKept = true // it covers the oldest times
			oldest = &bases[i]
		default:
			old = append(old, b)
		}
	}
	q := "SELECT name, object_key, size, archived_at FROM wal_segments WHERE service_id = $1 AND name NOT LIKE '%.history' AND "
	args := []any{svc.ID}
	switch {
	case oldest == nil && svc.PITR != nil:
		return old, nil, nil // nothing to recover from yet: keep the log
	case oldest == nil:
		q += "archived_at < $2"
		args = append(args, from)
	case oldest.WALStart != "":
		q += "name < $2"
		args = append(args, oldest.WALStart)
	default:
		q += "archived_at < $2"
		args = append(args, oldest.CreatedAt.Add(-walMargin))
	}
	segRows, err := s.pool.Query(ctx, q+" ORDER BY name LIMIT 5000", args...)
	if err != nil {
		return nil, nil, err
	}
	segs, err := pgx.CollectRows(segRows, func(row pgx.CollectableRow) (WALSegment, error) {
		var w WALSegment
		err := row.Scan(&w.Name, &w.Key, &w.Size, &w.ArchivedAt)
		return w, err
	})
	return old, segs, err
}

// DeleteWALSegments implements Store; the objects are the caller's to
// delete.
func (s *PostgresStore) DeleteWALSegments(ctx context.Context, serviceID string, names []string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM wal_segments WHERE service_id = $1 AND name = ANY($2)", serviceID, names)
	return err
}

// PITRLeftovers implements Store: databases with point-in-time recovery on,
// or with base backups or segments left from when it was.
func (s *PostgresStore) PITRLeftovers(ctx context.Context) ([]Service, error) {
	return s.listServices(ctx, s.pool,
		`s.pitr IS NOT NULL OR EXISTS (SELECT 1 FROM wal_segments w WHERE w.service_id = s.id)
		 OR EXISTS (SELECT 1 FROM backups b WHERE b.service_id = s.id AND b.kind = 'base')`)
}

// keepDrills is how many finished drills a database's history keeps.
const keepDrills = 60

// PruneDrills implements Store: drills beyond the newest keepDrills of each
// database go.
func (s *PostgresStore) PruneDrills(ctx context.Context) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM backups b USING (
		   SELECT service_id, number, row_number() OVER (PARTITION BY service_id ORDER BY number DESC) AS n
		   FROM backups WHERE kind = 'drill' AND status IN ('succeeded', 'failed')) old
		 WHERE b.service_id = old.service_id AND b.number = old.number AND old.n > $1`, keepDrills)
	return err
}

// RestoreRequest asks for a new database restored from another to a time.
type RestoreRequest struct {
	// Name is the new database's; it must be free.
	Name string
	// Target is the time to recover to; nil for the newest the log has.
	Target *time.Time
	// Base is the source's base backup to start from.
	Base int
}

// CreateRestoredDatabase implements Store: a new database beside source in
// its environment, with the same engine, version, schedules and passwords,
// which does not run until a point-in-time restore has filled its volume.
func (s *PostgresStore) CreateRestoredDatabase(ctx context.Context, project, env, source string, req RestoreRequest, now time.Time) (Service, Backup, Change, error) {
	env = environmentName(env)
	var svc Service
	var job Backup
	var change Change
	if !ValidServiceName(req.Name) {
		return svc, job, change, kindError(ErrInvalid, fmt.Errorf("service name %q must be lowercase letters, digits and dashes, at most 32 characters", req.Name))
	}
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		src, err := s.getService(ctx, tx, project, env, source, true)
		if err != nil {
			return err
		}
		if src.Database == nil || src.Database.Engine != EnginePostgres {
			return kindError(ErrInvalid, fmt.Errorf("%s is not a Postgres database", src.Label()))
		}
		var taken bool
		if err := tx.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM services s JOIN environments e ON e.id = s.environment_id JOIN projects p ON p.id = s.project_id"+whereService+")",
			project, env, req.Name).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return kindError(ErrConflict, fmt.Errorf("%s already has a service named %s; pick another name", serviceLabel(project, env, ""), req.Name))
		}
		// The copy's variables: the source's, with references to the
		// source's own values pointing at the copy's.
		spec := workload.Spec{Name: req.Name, Env: map[string]string{}}
		for k, v := range src.Spec.Env {
			spec.Env[k] = strings.ReplaceAll(v, "${{"+src.Name+".", "${{"+req.Name+".")
		}
		spec.MemoryBytes, spec.CPUMillis = src.Spec.MemoryBytes, src.Spec.CPUMillis
		spec.MemoryReserved, spec.CPUReserved = src.Spec.MemoryReserved, src.Spec.CPUReserved
		d := Database{Engine: src.Database.Engine, Version: src.Database.Version, Backup: src.Database.Backup, Keep: src.Database.Keep}
		settings := serviceSettings{database: &d, initialSecrets: maps.Clone(src.Secrets)}
		if svc, change, err = s.putServiceTx(ctx, tx, project, env, spec, settings, now, deployMeta{message: "restored from " + src.Name}); err != nil {
			return err
		}
		from, err := json.Marshal(RestoredFrom{ServiceID: src.ID, Service: src.Name, Target: req.Target, Base: req.Base})
		if err != nil {
			return err
		}
		if src.Drill != nil {
			raw, err := json.Marshal(src.Drill)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE services SET drill = $2 WHERE id = $1", svc.ID, raw); err != nil {
				return err
			}
		}
		// Its data has the passwords of its time, which may be older ones.
		if _, err := tx.Exec(ctx, "UPDATE services SET restored_from = $2, password_due = $3 WHERE id = $1", svc.ID, from, src.PasswordChangedAt != nil); err != nil {
			return err
		}
		var more Change
		if job, more, err = s.queueBackupTx(ctx, tx, project, env, req.Name,
			BackupRequest{Kind: KindPITR, Trigger: BackupManual, RestoreOf: req.Base, SourceID: src.ID, TargetTime: req.Target}, now); err != nil {
			return err
		}
		for _, n := range more.Nodes {
			change.Nodes = appendNode(change.Nodes, n)
		}
		if svc, err = s.getService(ctx, tx, project, env, req.Name, false); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, job, change, err
}

// SwitchReferences implements Store: the services of an environment that
// refer to from's variables refer to to's instead, and are deployed again.
// It returns their names.
func (s *PostgresStore) SwitchReferences(ctx context.Context, project, env, from, to string, now time.Time) ([]string, Change, error) {
	env = environmentName(env)
	var switched []string
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		target, err := s.getService(ctx, tx, project, env, to, true)
		if err != nil {
			return err
		}
		if target.Restoring() {
			return kindError(ErrInvalid, fmt.Errorf("%s is still being restored; switch once it runs", target.Label()))
		}
		if _, err := s.getService(ctx, tx, project, env, from, false); err != nil {
			return err
		}
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		all, err := s.listServices(ctx, tx, "s.environment_id = $1", e.id)
		if err != nil {
			return err
		}
		old, repl := "${{"+from+".", "${{"+to+"."
		var changed []Service
		for i, o := range all {
			if o.Name == from || o.Name == to {
				continue
			}
			touched := false
			vars := maps.Clone(o.Spec.Env)
			for k, v := range vars {
				if strings.Contains(v, old) {
					vars[k] = strings.ReplaceAll(v, old, repl)
					touched = true
				}
			}
			if !touched {
				continue
			}
			all[i].Spec.Env = vars
			raw, err := json.Marshal(all[i].Spec)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE services SET spec = $2, updated_at = $3 WHERE id = $1", o.ID, raw, now); err != nil {
				return err
			}
			changed = append(changed, all[i])
		}
		shared, err := s.switchShared(ctx, tx, e.id, old, repl)
		if err != nil {
			return err
		}
		if len(changed) == 0 && !shared {
			return nil
		}
		if all, err = s.withShared(ctx, tx, e.id, all); err != nil {
			return err
		}
		resolved, _, err := resolveVariables(scopeLabel(project, env), all, true)
		if err != nil {
			return kindError(ErrInvalid, err)
		}
		// Those that use it through a shared variable have it switched too.
		for _, o := range all {
			if o.shared || o.Resolved == nil || maps.Equal(o.Resolved, resolved[o.Name]) ||
				slices.ContainsFunc(changed, func(c Service) bool { return c.ID == o.ID }) {
				continue
			}
			changed = append(changed, o)
		}
		for _, o := range changed {
			switched = append(switched, o.Name)
			if err := s.redeployResolved(ctx, tx, o, resolved[o.Name], fmt.Sprintf("now uses %s instead of %s", to, from), now, &change); err != nil {
				return err
			}
		}
		if target.RestoredFrom != nil && target.RestoredFrom.Service == from {
			if _, err := tx.Exec(ctx,
				"UPDATE services SET restored_from = jsonb_set(restored_from, '{switched_at}', to_jsonb($2::timestamptz)) WHERE id = $1",
				target.ID, now); err != nil {
				return err
			}
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return switched, change, err
}

// scanDrills reads a service's drill, point-in-time recovery and restore
// columns.
func scanDrills(svc *Service, drill, pitr, restoredFrom []byte, sum DrillSummary, status string) error {
	if drill != nil {
		svc.Drill = &DrillSettings{}
		if err := json.Unmarshal(drill, svc.Drill); err != nil {
			return fmt.Errorf("drill: %w", err)
		}
	}
	if pitr != nil {
		svc.PITR = &PITRSettings{}
		if err := json.Unmarshal(pitr, svc.PITR); err != nil {
			return fmt.Errorf("point-in-time recovery: %w", err)
		}
	}
	if restoredFrom != nil {
		svc.RestoredFrom = &RestoredFrom{}
		if err := json.Unmarshal(restoredFrom, svc.RestoredFrom); err != nil {
			return fmt.Errorf("restored from: %w", err)
		}
	}
	if sum.Number > 0 {
		sum.Status = BackupStatus(status)
		svc.LastDrill = &sum
	}
	return nil
}

// DrillEnv is the plain variables a database's drill copy runs with: the
// user and database names it has, so the grants in a dump still apply. The
// copy gets passwords of its own.
func (svc Service) DrillEnv() map[string]string {
	out := map[string]string{}
	if svc.Database == nil {
		return out
	}
	for k, def := range engines[svc.Database.Engine].plain {
		v := svc.Spec.Env[k]
		if v == "" || HasReference(v) {
			v = def
		}
		out[k] = v
	}
	return out
}
