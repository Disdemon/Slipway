package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Which times the log in the bucket can bring a database back to. A segment
// that is missing ends what a base backup before it can do: see
// docs/adr/0127-backups-of-every-database.md.

// walStretch is a run of segments with none missing.
type walStretch struct {
	first, last string
	// end is when the last one was archived.
	end time.Time
}

// stretches are the unbroken runs of a database's log, oldest first. A name is
// a timeline, a log file and a segment in it, in hexadecimal. How many segments
// a log file has depends on their size; the highest number seen says it.
func (s *PostgresStore) stretches(ctx context.Context, serviceID string) ([]walStretch, error) {
	rows, err := s.pool.Query(ctx, `
		WITH w AS (
		  SELECT name, archived_at, ('x' || substr(name, 1, 8))::bit(32)::bigint AS tl,
		    ('x' || substr(name, 9, 8))::bit(32)::bigint AS log, ('x' || substr(name, 17, 8))::bit(32)::bigint AS seg
		  FROM wal_segments WHERE service_id = $1 AND length(name) = 24
		), p AS (
		  SELECT *, lag(name) OVER o AS pname, lag(archived_at) OVER o AS pat, lag(tl) OVER o AS ptl, lag(log) OVER o AS plog,
		    lag(seg) OVER o AS pseg, max(seg) OVER () AS top
		  FROM w WINDOW o AS (ORDER BY name)
		), f AS (
		  SELECT *, (log = plog AND seg = pseg + 1)
		      OR (log = plog + 1 AND seg = 0 AND pseg = top AND pseg >= 3 AND (pseg & (pseg + 1)) = 0) AS follows
		  FROM p
		)
		SELECT name, pname, pat FROM f
		WHERE pname IS NULL OR NOT (follows OR (tl > ptl AND (log, seg) <= (plog, pseg)))
		UNION ALL
		SELECT NULL, name, archived_at FROM (SELECT name, archived_at FROM w ORDER BY name DESC LIMIT 1) l
		ORDER BY name NULLS LAST`, serviceID)
	if err != nil {
		return nil, err
	}
	var out []walStretch
	var first, last *string
	var at *time.Time
	_, err = pgx.ForEachRow(rows, []any{&first, &last, &at}, func() error {
		if last != nil {
			out[len(out)-1].last, out[len(out)-1].end = *last, *at
		}
		if first != nil {
			out = append(out, walStretch{first: *first})
		}
		return nil
	})
	return out, err
}

// firstSegment is the first segment a base backup needs, or nothing if it does
// not say and there is none from around then.
func (s *PostgresStore) firstSegment(ctx context.Context, base Backup) (string, error) {
	if base.WALStart != "" {
		return base.WALStart, nil
	}
	var name *string
	err := s.pool.QueryRow(ctx, "SELECT min(name) FROM wal_segments WHERE service_id = $1 AND length(name) = 24 AND archived_at >= $2",
		base.ServiceID, base.CreatedAt.Add(-walMargin)).Scan(&name)
	if name == nil {
		return "", err
	}
	return *name, err
}

// stretchOf is the stretch a base backup that needs start begins in, or -1 when
// that segment is missing.
func stretchOf(all []walStretch, start string) int {
	for i, w := range all {
		if start != "" && w.first <= start && start <= w.last {
			return i
		}
	}
	return -1
}

// pitrWindow is the times one base backup can bring the database back to.
type pitrWindow struct {
	base        Backup
	from, until time.Time
	// end is when the last segment it can replay was archived.
	end time.Time
	// newest is set when the log goes on from it to the newest there is.
	newest bool
}

// pitrWindows are the times each finished base backup covers, oldest first.
func (s *PostgresStore) pitrWindows(ctx context.Context, serviceID string) ([]pitrWindow, error) {
	all, err := s.stretches(ctx, serviceID)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	// Everything archived before the spool was last empty is in the bucket,
	// and Postgres archives what it writes within archiveTimeout; with
	// segments waiting, only up to the newest that left.
	var caughtUp *time.Time
	err = s.pool.QueryRow(ctx, "SELECT caught_up_at FROM pitr_status WHERE service_id = $1 AND pending = 0", serviceID).Scan(&caughtUp)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, "SELECT "+backupCols+` FROM backups b
		WHERE b.service_id = $1 AND b.kind = 'base' AND b.status = 'succeeded' ORDER BY b.finished_at, b.number`, serviceID)
	if err != nil {
		return nil, err
	}
	bases, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Backup, error) { return scanBackup(row) })
	if err != nil {
		return nil, err
	}
	var out []pitrWindow
	for _, b := range bases {
		start, err := s.firstSegment(ctx, b)
		if err != nil {
			return nil, err
		}
		i := stretchOf(all, start)
		if i < 0 || b.FinishedAt == nil {
			continue
		}
		w := pitrWindow{base: b, from: *b.FinishedAt, until: all[i].end, end: all[i].end, newest: i == len(all)-1}
		if w.newest && caughtUp != nil {
			if t := caughtUp.Add(-archiveTimeout); t.After(w.until) {
				w.until = t
			}
		}
		if !w.until.Before(w.from) {
			out = append(out, w)
		}
	}
	return out, nil
}

// PITRGap is a time a database cannot be brought back to, between two it can.
type PITRGap struct {
	From time.Time `json:"from"`
	// Until is nil while it lasts: until the next base backup.
	Until *time.Time `json:"until,omitempty"`
}

// span sets the times windows cover together, and those they leave out.
func (st *PITRStatus) span(windows []pitrWindow) {
	if len(windows) == 0 {
		return
	}
	from, until := windows[0].from, windows[0].until
	newest := false
	for _, w := range windows {
		if w.from.After(until) {
			next := w.from
			st.Gaps = append(st.Gaps, PITRGap{From: until, Until: &next})
		}
		if w.until.After(until) {
			until = w.until
		}
		newest = newest || w.newest
	}
	if !newest {
		st.Gaps = append(st.Gaps, PITRGap{From: until})
	}
	st.From, st.Until = &from, &until
}

// BaseFor implements Store: the base backup to start from to bring a database
// back to target, or to the newest time there is for no target, and when the
// last of the log it can replay was archived.
func (s *PostgresStore) BaseFor(ctx context.Context, serviceID string, target *time.Time) (Backup, time.Time, error) {
	windows, err := s.pitrWindows(ctx, serviceID)
	if err != nil {
		return Backup{}, time.Time{}, err
	}
	for i := len(windows) - 1; i >= 0; i-- {
		if w := windows[i]; target == nil || !target.Before(w.from) && !target.After(w.until) {
			return w.base, w.end, nil
		}
	}
	return Backup{}, time.Time{}, kindError(ErrInvalid, errors.New("no base backup and the log after it reach that time; pick another"))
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
// hour past the target (or all, for no target), and none after one that is
// missing. Timeline histories all go.
func (s *PostgresStore) WALForRestore(ctx context.Context, serviceID string, baseNumber int, target *time.Time) ([]WALSegment, error) {
	base, err := scanBackup(s.pool.QueryRow(ctx, "SELECT "+backupCols+" FROM backups b WHERE b.service_id = $1 AND b.number = $2 AND b.kind = 'base'",
		serviceID, baseNumber))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, kindError(ErrNotFound, fmt.Errorf("base backup #%d is gone", baseNumber))
	}
	if err != nil {
		return nil, err
	}
	all, err := s.stretches(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	start, err := s.firstSegment(ctx, base)
	if err != nil {
		return nil, err
	}
	i := stretchOf(all, start)
	if i < 0 || target != nil && i < len(all)-1 && target.After(all[i].end) {
		return nil, kindError(ErrInvalid, fmt.Errorf("part of the log after base backup #%d is missing; pick another time", baseNumber))
	}
	q := `SELECT name, object_key, size, archived_at FROM wal_segments
	      WHERE service_id = $1 AND name NOT LIKE '%.backup' AND (name LIKE '%.history' OR (name >= $2 AND left(name, 24) <= $3`
	args := []any{serviceID, start, all[i].last}
	if target != nil {
		q += " AND archived_at <= $4"
		args = append(args, target.Add(walAfter))
	}
	rows, err := s.pool.Query(ctx, q+")) ORDER BY name", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (WALSegment, error) {
		var w WALSegment
		err := row.Scan(&w.Name, &w.Key, &w.Size, &w.ArchivedAt)
		return w, err
	})
}

// logBroken reports whether a segment after a database's newest base backup is
// missing, so that it takes another to go on from.
func (s *PostgresStore) logBroken(ctx context.Context, serviceID string) (bool, error) {
	base, err := scanBackup(s.pool.QueryRow(ctx, "SELECT "+backupCols+` FROM backups b
		WHERE b.service_id = $1 AND b.kind = 'base' AND b.status = 'succeeded' ORDER BY b.number DESC LIMIT 1`, serviceID))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && base.WALStart == "" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	all, err := s.stretches(ctx, serviceID)
	if err != nil || len(all) == 0 {
		return false, err
	}
	// Until its own segments arrive, the log is all from before it.
	return all[len(all)-1].last >= base.WALStart && stretchOf(all, base.WALStart) != len(all)-1, nil
}
