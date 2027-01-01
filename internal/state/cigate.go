package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/workload"
)

// Deploying a pushed commit only once its CI passes: the builds that wait,
// and what was learned about them. See docs/adr/0052-wait-for-ci.md.

// How long a build waits for CI, unless the service says otherwise, and the
// bounds of what it may say.
const (
	DefaultCITimeout = time.Hour
	MinCITimeout     = time.Minute
	MaxCITimeout     = 24 * time.Hour
)

// How long after a push checks are given to report before passing ones are
// believed, unless the service says otherwise, and the bounds of what it may
// say. A check from outside the git host can be minutes late to appear.
const (
	DefaultCIMinWait = 2 * time.Minute
	MinCIMinWait     = 30 * time.Second
	MaxCIMinWait     = time.Hour
)

// CIMinWait is the least a build of the source waits for CI.
func (g GitSource) CIMinWait() time.Duration {
	if g.CIMinWaitSeconds == 0 {
		return DefaultCIMinWait
	}
	return time.Duration(g.CIMinWaitSeconds) * time.Second
}

// Waits reports whether pushed commits of the source wait for CI.
func (g GitSource) Waits() bool { return g.WaitForCI != nil && *g.WaitForCI }

// CITimeout is how long a build of the source waits for CI.
func (g GitSource) CITimeout() time.Duration {
	if g.CITimeoutSeconds == 0 {
		return DefaultCITimeout
	}
	return time.Duration(g.CITimeoutSeconds) * time.Second
}

// KeepCIGate fills in what g does not say about waiting for CI from what the
// service had.
func (g GitSource) KeepCIGate(old *GitSource) GitSource {
	if old == nil {
		return g
	}
	if g.WaitForCI == nil {
		g.WaitForCI = old.WaitForCI
	}
	if g.CITimeoutSeconds == 0 && g.Waits() {
		g.CITimeoutSeconds = old.CITimeoutSeconds
	}
	if g.CIMinWaitSeconds == 0 && g.Waits() {
		g.CIMinWaitSeconds = old.CIMinWaitSeconds
	}
	return g
}

// normalizedCI checks the gate settings. Only "on" is kept, with a wait limit
// when it is not the default.
func (g GitSource) normalizedCI() (GitSource, error) {
	if !g.Waits() {
		g.WaitForCI, g.CITimeoutSeconds, g.CIMinWaitSeconds = nil, 0, 0
		return g, nil
	}
	if g.CITimeoutSeconds != 0 {
		if t := g.CITimeout(); t < MinCITimeout || t > MaxCITimeout {
			return g, fmt.Errorf("the wait for CI, %s, must be between 1m and 24h", t)
		}
	}
	if g.CITimeout() == DefaultCITimeout {
		g.CITimeoutSeconds = 0
	}
	if g.CIMinWaitSeconds != 0 {
		if t := g.CIMinWait(); t < MinCIMinWait || t > MaxCIMinWait {
			return g, fmt.Errorf("the minimum wait for CI, %s, must be between 30s and 1h", t)
		}
	}
	if g.CIMinWait() == DefaultCIMinWait {
		g.CIMinWaitSeconds = 0
	}
	return g, nil
}

func sameCIGate(a, b GitSource) bool {
	return a.Waits() == b.Waits() && (!a.Waits() || a.CITimeout() == b.CITimeout() && a.CIMinWait() == b.CIMinWait())
}

// WaitingBuild is a build held until CI passes.
type WaitingBuild struct {
	Service Service
	Number  int
	Commit  string
	Trigger string
	// Since is when it began to wait.
	Since time.Time
	// NextAt is when the host is to be asked again.
	NextAt time.Time
	// GreenAt is since when every check had succeeded, Checks how many there
	// were then; zero if they had not.
	GreenAt time.Time
	Checks  int
	Message string
	URL     string
}

// CIState is what was last learned about a waiting build.
type CIState struct {
	NextAt  time.Time
	GreenAt time.Time
	Checks  int
	Message string
	URL     string
}

// WaitingBuilds implements Store.
func (s *PostgresStore) WaitingBuilds(ctx context.Context) ([]WaitingBuild, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT service_id, number, commit, trigger, created_at, ci_next_at, ci_green_at, ci_checks, message, ci_url
		 FROM builds WHERE status = 'waiting' ORDER BY created_at, service_id, number`)
	if err != nil {
		return nil, err
	}
	var ids []string
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WaitingBuild, error) {
		var w WaitingBuild
		var id string
		var next, green *time.Time
		if err := row.Scan(&id, &w.Number, &w.Commit, &w.Trigger, &w.Since, &next, &green, &w.Checks, &w.Message, &w.URL); err != nil {
			return w, err
		}
		if next != nil {
			w.NextAt = *next
		}
		if green != nil {
			w.GreenAt = *green
		}
		ids = append(ids, id)
		return w, nil
	})
	if err != nil {
		return nil, err
	}
	kept := out[:0]
	for i, w := range out {
		svc, err := s.scanService(s.pool.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", ids[i]))
		if errors.Is(err, pgx.ErrNoRows) {
			continue // removed meanwhile
		}
		if err != nil {
			return nil, err
		}
		w.Service = svc
		kept = append(kept, w)
	}
	return kept, nil
}

// SetCIState implements Store. It does nothing for a build that no longer
// waits.
func (s *PostgresStore) SetCIState(ctx context.Context, serviceID string, number int, st CIState) error {
	var green *time.Time
	if !st.GreenAt.IsZero() {
		green = &st.GreenAt
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE builds SET ci_next_at = $3, ci_green_at = $4, ci_checks = $5, message = $6, ci_url = $7
		 WHERE service_id = $1 AND number = $2 AND status = 'waiting'`,
		serviceID, number, st.NextAt, green, st.Checks, st.Message, st.URL)
	return err
}

// MarkCIDue implements Store: the builds waiting on a commit of a repository
// are looked at by due, if they were not to be sooner. It returns how many
// there are.
func (s *PostgresStore) MarkCIDue(ctx context.Context, repository, commit string, due time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE builds b SET ci_next_at = least(b.ci_next_at, $3::timestamptz) FROM services s
		 WHERE s.id = b.service_id AND b.status = 'waiting' AND b.commit = $2
		   AND lower(s.git->>'repository') = $1`,
		strings.ToLower(repository), commit, due)
	return int(tag.RowsAffected()), err
}

// ReleaseBuild implements Store: CI passed, so a waiting build is given to a
// builder, replacing any build under way. ok is false if the build no longer
// waits. ErrInvalid if no server builds.
func (s *PostgresStore) ReleaseBuild(ctx context.Context, serviceID string, number int, now time.Time) (b Build, change Change, ok bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		svc, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1 FOR UPDATE OF s", serviceID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var status string
		err = tx.QueryRow(ctx, "SELECT status FROM builds WHERE service_id = $1 AND number = $2 FOR UPDATE", serviceID, number).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && BuildStatus(status) != BuildWaiting) {
			return nil
		}
		if err != nil {
			return err
		}
		builder, err := chooseBuilder(ctx, tx, svc.NodeID, nil)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx,
			`UPDATE builds SET status = 'canceled', message = $3, finished_at = $4
			 WHERE service_id = $1 AND number < $2 AND status IN ('queued', 'running') RETURNING coalesce(node_id, '')`,
			serviceID, number, fmt.Sprintf("superseded by build #%d", number), now)
		if err != nil {
			return err
		}
		nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE builds SET status = 'queued', held = false, node_id = $3, message = '', ci_url = '', ci_next_at = NULL,
			   variables = $4 WHERE service_id = $1 AND number = $2`,
			serviceID, number, builder, len(svc.BuildVars) > 0); err != nil {
			return err
		}
		nodes = append(nodes, builder)
		slices.Sort(nodes)
		change.Nodes = slices.DeleteFunc(slices.Compact(nodes), func(n string) bool { return n == "" })
		if b, err = scanBuild(tx.QueryRow(ctx, "SELECT "+buildCols+" FROM builds b WHERE b.service_id = $1 AND b.number = $2", serviceID, number), false); err != nil {
			return err
		}
		ok = true
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return b, change, ok, err
}

// FailCIBuild implements Store: a waiting build ends without being built. ok
// is false if it no longer waits.
func (s *PostgresStore) FailCIBuild(ctx context.Context, serviceID string, number int, message, url string, now time.Time) (ok bool, err error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE builds SET status = 'ci_failed', message = $3, ci_url = $4, ci_next_at = NULL, finished_at = $5
		 WHERE service_id = $1 AND number = $2 AND status = 'waiting'`,
		serviceID, number, message, url, now)
	return err == nil && tag.RowsAffected() == 1, err
}

// SetCIGate implements Store: it turns waiting for CI on or off for a service
// built from git. A timeout of zero keeps the one it has, or the default.
func (s *PostgresStore) SetCIGate(ctx context.Context, project, env, name string, wait bool, timeout, minWait time.Duration, now time.Time) (Service, error) {
	var svc Service
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if old.Git == nil || old.Git.Uploaded() {
			return kindError(ErrInvalid, fmt.Errorf("%s is not built from a git repository, so no push builds it", old.Label()))
		}
		g := *old.Git
		g.WaitForCI, g.CITimeoutSeconds, g.CIMinWaitSeconds = &wait, int(timeout/time.Second), int(minWait/time.Second)
		if g, err = g.KeepCIGate(old.Git).Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		svc = old
		if sameCIGate(*old.Git, g) {
			return nil
		}
		svc.Git, svc.UpdatedAt = &g, now
		source, err := json.Marshal(g)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET git = $2, updated_at = $3 WHERE id = $1", svc.ID, source, now); err != nil {
			return err
		}
		return recordConfigChange(ctx, tx, svc.ID, describeChange(old, true, svc), now)
	})
	return svc, err
}

// requeueWaiting puts a build that waited for CI back to waiting, as the
// newest, after a build of the running commit took its place in line. It
// keeps the time it has waited.
func requeueWaiting(ctx context.Context, tx pgx.Tx, serviceID string, waiting int, now time.Time) error {
	var number int
	if err := tx.QueryRow(ctx, "SELECT max(number) + 1 FROM builds WHERE service_id = $1", serviceID).Scan(&number); err != nil {
		return err
	}
	var workloadName, commit string
	if err := tx.QueryRow(ctx,
		`SELECT s.workload, b.commit FROM builds b JOIN services s ON s.id = b.service_id WHERE b.service_id = $1 AND b.number = $2`,
		serviceID, waiting).Scan(&workloadName, &commit); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO builds (service_id, number, source, commit, branch, trigger, title, image, status, created_at, variables, held, ci_next_at, ci_url)
		 SELECT service_id, $3, source, commit, branch, trigger, title, $4, 'waiting', created_at, variables, true, $5, ci_url
		 FROM builds WHERE service_id = $1 AND number = $2`,
		serviceID, waiting, number, workload.BuiltImage(workloadName, number, commit), now); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE builds SET message = $3 WHERE service_id = $1 AND number = $2",
		serviceID, waiting, fmt.Sprintf("superseded by build #%d", number))
	return err
}
