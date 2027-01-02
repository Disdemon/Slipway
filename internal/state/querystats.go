package state

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Counting a database's statements, for its Overview tab. PostgreSQL and
// MariaDB do it only if they are started so; the others do it anyway. See
// docs/adr/0100-database-overview.md.

// queryStatsFlags start an engine with its counting on.
var queryStatsFlags = map[string][]string{
	EnginePostgres: {"-c", "shared_preload_libraries=pg_stat_statements"},
	EngineMariaDB:  {"--performance-schema=ON"},
}

// queryStatsServer is the program those flags are for.
var queryStatsServer = map[string]string{EnginePostgres: "postgres", EngineMariaDB: "mariadbd"}

// countsQueries reports whether a new database counts its statements.
// MariaDB's counting takes memory a small server misses, so there it is on
// request only.
func (d *Database) countsQueries() bool { return d != nil && d.Engine == EnginePostgres }

// QueryStatsOption reports whether counting a database's statements is a
// choice.
func (d *Database) QueryStatsOption() bool { return d != nil && queryStatsFlags[d.Engine] != nil }

// withQueryStats runs a database with its counting on. It comes last: the
// flags go on the end of what starts it.
func (svc Service) withQueryStats(w workload.Spec) workload.Spec {
	if !svc.QueryStats || !svc.Database.QueryStatsOption() {
		return w
	}
	flags, server := queryStatsFlags[svc.Database.Engine], queryStatsServer[svc.Database.Engine]
	switch {
	case len(w.Command) == 0:
		w.Command = append([]string{server}, flags...)
	case strings.Contains(strings.Join(w.Command, " "), "shared_preload_libraries"):
		// Its owner chose the libraries.
	case len(w.Command) == 3 && w.Command[0] == "sh" && w.Command[1] == "-c":
		w.Command = []string{"sh", "-c", w.Command[2] + " " + strings.Join(flags, " ")}
	case w.Command[0] == server || strings.HasPrefix(w.Command[0], "-"):
		w.Command = append(slices.Clone(w.Command), flags...)
	}
	return w
}

// SetQueryStats implements Store.
func (s *PostgresStore) SetQueryStats(ctx context.Context, project, env, name string, on bool, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, environmentName(env), name, true)
		if err != nil {
			return err
		}
		if !cur.Database.QueryStatsOption() {
			return kindError(ErrInvalid, fmt.Errorf("%s has no counting to turn on or off: that is for PostgreSQL and MariaDB databases", cur.Label()))
		}
		if err := notUpgrading(cur); err != nil {
			return err
		}
		if cur.QueryStats != on {
			if _, err := tx.Exec(ctx, "UPDATE services SET query_stats = $2, updated_at = $3 WHERE id = $1", cur.ID, on, now); err != nil {
				return err
			}
			change.Nodes = appendPlacementNodes(change.Nodes, cur)
		}
		if svc, err = s.getService(ctx, tx, project, environmentName(env), name, false); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, change, err
}
