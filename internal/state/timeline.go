package state

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The project timeline: what changed and what broke, newest first, from the
// records Slipway keeps anyway. See docs/adr/0043-project-timeline.md.

// The kinds of timeline event.
const (
	EventDeploy   = "deploy"   // a deploy, a build's deploy or a redeploy
	EventRollback = "rollback" // a rollback, by hand or automatic
	EventChange   = "change"   // a change to a service that deployed nothing
	EventAlert    = "alert"    // an alert, from when it fired until it resolved
	EventBackup   = "backup"   // a failed backup, drill or base backup
	EventRestore  = "restore"  // a restore, or a point-in-time restore
	EventMove     = "move"     // a move to another server that finished or failed
	EventCron     = "cron"     // a cron run that failed, timed out or was missed
	EventAI       = "ai"       // an AI plan that ran
	EventAction   = "action"   // another change someone made, from the audit log
	EventSkip     = "skip"     // a push that did not build a service
	EventCI       = "ci"       // a commit that waits for CI, or was refused by it
)

// TimelineEvent is one thing that happened in a project.
type TimelineEvent struct {
	At          time.Time `json:"at"`
	Kind        string    `json:"kind"`
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	Service     string    `json:"service,omitempty"`
	NodeID      string    `json:"node_id,omitempty"`
	Title       string    `json:"title"`
	// Changes says what changed, by name; never a value.
	Changes []string `json:"changes,omitempty"`
	// Status is ok, failed, pending, superseded, firing or resolved, and
	// waiting or ci_failed for a commit held by CI.
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	// Number is the deploy's, backup's or cron run's.
	Number int `json:"number,omitempty"`
	// Commit is what a deploy was built from, and CommitTitle the first line
	// of its message.
	Commit      string `json:"commit,omitempty"`
	CommitTitle string `json:"commit_title,omitempty"`
	// URL links to the check that holds or refused a commit.
	URL string `json:"url,omitempty"`
	// Until is when an alert resolved, or a deploy finished.
	Until *time.Time `json:"until,omitempty"`
	// Actor and Address say who made a change and from where; the API shows
	// them to admins only.
	Actor   string `json:"actor,omitempty"`
	Address string `json:"address,omitempty"`
}

// TimelineFilter narrows a timeline. Project, Projects or NodeID is
// required.
type TimelineFilter struct {
	Project string
	// Projects keeps what happened in any of these.
	Projects []string
	// Environment is one environment's name; empty is all of them.
	Environment string
	Service     string
	// NodeID keeps what happened to the services on one server, and to it.
	NodeID string
	// Since and Before bound the times; Before zero is now.
	Since, Before time.Time
	Limit         int
}

// MaxTimeline is the most events one page has.
const MaxTimeline = 500

// timelineActions are the audit actions the timeline shows, with how it
// names each. They are changes that make no deploy of their own: deploys
// say what the actions that make one changed.
var timelineActions = map[string]string{
	"service.delete":         "Removed %s",
	"service.copy_old":       "Copying the old data into %s started",
	"service.copy_done":      "Copying the old data into %s ended",
	"backup.restore":         "Restore of %s started",
	"backup.volume_settings": "Volume backups of %s changed",
	"backup.schedule":        "Backup schedule of %s changed",
	"database.public":        "Public access to %s changed",
	"database.switch":        "Services switched to %s",
	"pitr.restore":           "Point-in-time restore of %s started",
	"pitr.settings":          "Point-in-time recovery of %s changed",
	"database.password":      "The password of %s changed",
	"database.login_add":     "Look-only login of %s made",
	"database.login_remove":  "Look-only login of %s removed",
	"database.upgrade_done":  "Move of %s to another version ended",
	"database.practice_done": "Practice of a newer version of %s ended",
	"database.upgrade_back":  "%s goes back to its older version",
	"database.pool_on":       "Connection pool of %s changed",
	"database.pool_off":      "Connection pool of %s removed",
	"database.query_stats":   "Counting the queries of %s changed",
	"drill.settings":         "Restore drills of %s changed",
	"cron.create":            "Cron job added to %s",
	"cron.update":            "Cron job of %s changed",
	"cron.delete":            "Cron job of %s removed",
	"environment.create":     "Environment created",
	"environment.delete":     "Environment removed",
	"preview.settings.set":   "Preview settings changed",
	"preview.remove":         "Preview removed",
	"shared.set":             "Shared variables changed",
	"environment.update":     "Environment settings changed",
	"changes.deploy":         "Changes deployed together",
	"changes.copy":           "Changes copied from another environment",
	"stack.apply":            "Compose stack %s applied",
	"stack.update":           "App %s updated to its newer version",
	"stack.delete":           "Compose stack %s removed",
	"template.deploy":        "Template deployed",
	"template.save":          "Saved as a template",
	"project.eject":          "slipway.toml exported",
}

// timelineQuery builds one source's query: its filters, then the time
// bounds and the limit.
type timelineQuery struct {
	where []string
	args  []any
}

func (q *timelineQuery) add(cond string, arg any) {
	q.args = append(q.args, arg)
	q.where = append(q.where, strings.ReplaceAll(cond, "?", fmt.Sprintf("$%d", len(q.args))))
}

// addSame adds a condition that names its one argument more than once, as
// $%[1]d.
func (q *timelineQuery) addSame(format string, arg any) {
	q.args = append(q.args, arg)
	q.where = append(q.where, fmt.Sprintf(format, len(q.args)))
}

// inProject keeps the filter's projects, whose name is in column.
func (f TimelineFilter) inProject(q *timelineQuery, column string) {
	if f.Project != "" {
		q.add(column+" = ?", f.Project)
	}
	if len(f.Projects) > 0 {
		q.add(column+" = ANY(?)", f.Projects)
	}
}

// envCond matches an environment in a table that records production as ”.
const envCond = "(environment = $%[1]d OR (environment = '' AND $%[1]d = '" + DefaultEnvironment + "'))"

func (q *timelineQuery) sql(selectFrom, at string, f TimelineFilter) string {
	q.add(at+" >= ?", f.Since)
	q.add(at+" < ?", f.Before)
	where := strings.Join(q.where, " AND ")
	q.args = append(q.args, f.Limit)
	return fmt.Sprintf("%s WHERE %s ORDER BY %s DESC LIMIT $%d", selectFrom, where, at, len(q.args))
}

// serviceScope filters a query joined to services s, environments e and
// projects p.
func serviceScope(f TimelineFilter) *timelineQuery {
	q := &timelineQuery{}
	f.inProject(q, "p.name")
	if f.Environment != "" {
		q.add("e.name = ?", f.Environment)
	}
	if f.Service != "" {
		q.add("s.name = ?", f.Service)
	}
	if f.NodeID != "" {
		q.addSame("(s.node_id = $%[1]d OR EXISTS (SELECT 1 FROM service_replicas r WHERE r.service_id = s.id AND r.node_id = $%[1]d))", f.NodeID)
	}
	return q
}

const serviceJoin = ` JOIN services s ON s.id = x.service_id
	JOIN environments e ON e.id = s.environment_id JOIN projects p ON p.id = e.project_id`

// Timeline implements Store.
func (s *PostgresStore) Timeline(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	if f.Project == "" && len(f.Projects) == 0 && f.NodeID == "" {
		return nil, kindError(ErrInvalid, fmt.Errorf("a timeline is of a project or a server"))
	}
	if f.Limit <= 0 || f.Limit > MaxTimeline {
		f.Limit = MaxTimeline
	}
	if f.Before.IsZero() {
		f.Before = time.Now().Add(time.Minute)
	}
	sources := []func(context.Context, TimelineFilter) ([]TimelineEvent, error){
		s.timelineDeploys, s.timelineChanges, s.timelineAlerts, s.timelineBackups, s.timelineCron, s.timelineSkips, s.timelineCI, s.timelineMoves,
	}
	if f.NodeID == "" {
		sources = append(sources, s.timelineAI, s.timelineAudit)
	}
	var out []TimelineEvent
	for _, src := range sources {
		evs, err := src(ctx, f)
		if err != nil {
			return nil, err
		}
		out = append(out, evs...)
	}
	slices.SortStableFunc(out, func(a, b TimelineEvent) int { return b.At.Compare(a.At) })
	if len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (s *PostgresStore) timelineDeploys(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := serviceScope(f)
	sql := q.sql(`SELECT x.created_at, p.name, e.name, s.name, coalesce(s.node_id, ''), x.number, x.status, x.message,
		coalesce(x.rollback_of, 0), x.automatic, x.changes, x.actor, x.actor_address, x.finished_at,
		coalesce(b.commit, ''), coalesce(b.title, '')
		FROM deploys x LEFT JOIN builds b ON b.service_id = x.service_id AND b.deploy = x.number`+serviceJoin, "x.created_at", f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		var ev TimelineEvent
		var status string
		var rollbackOf int
		var automatic bool
		var changes []byte
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &ev.NodeID, &ev.Number, &status, &ev.Message,
			&rollbackOf, &automatic, &changes, &ev.Actor, &ev.Address, &ev.Until, &ev.Commit, &ev.CommitTitle); err != nil {
			return ev, err
		}
		_ = json.Unmarshal(changes, &ev.Changes)
		ev.Status = deployEventStatus(status)
		switch {
		case rollbackOf > 0 && automatic:
			ev.Kind, ev.Title = EventRollback, fmt.Sprintf("Rolled back to #%d automatically", rollbackOf)
		case rollbackOf > 0:
			ev.Kind, ev.Title = EventRollback, fmt.Sprintf("Rolled back to #%d", rollbackOf)
		case slices.Equal(ev.Changes, []string{"created"}):
			ev.Kind, ev.Title, ev.Changes = EventDeploy, "Created", nil
		case len(ev.Changes) == 0 && ev.Message == "redeploy":
			ev.Kind, ev.Title, ev.Message = EventDeploy, "Redeployed", ""
		default:
			ev.Kind, ev.Title = EventDeploy, fmt.Sprintf("Deploy #%d", ev.Number)
			if ev.Message == "redeploy" {
				ev.Message = ""
			}
		}
		return ev, nil
	})
}

func deployEventStatus(s string) string {
	switch DeployStatus(s) {
	case DeploySucceeded:
		return "ok"
	case DeployFailed:
		return "failed"
	}
	return s
}

func (s *PostgresStore) timelineChanges(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := serviceScope(f)
	sql := q.sql(`SELECT x.created_at, p.name, e.name, s.name, coalesce(s.node_id, ''), x.changes, x.actor, x.actor_address
		FROM config_changes x`+serviceJoin, "x.created_at", f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		ev := TimelineEvent{Kind: EventChange, Title: "Settings changed", Status: "ok"}
		var changes []byte
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &ev.NodeID, &changes, &ev.Actor, &ev.Address); err != nil {
			return ev, err
		}
		_ = json.Unmarshal(changes, &ev.Changes)
		if len(ev.Changes) == 1 && strings.HasPrefix(ev.Changes[0], "replicas ") {
			ev.Title = "Scaled"
		}
		return ev, nil
	})
}

func (s *PostgresStore) timelineAlerts(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := &timelineQuery{}
	f.inProject(q, "project")
	if f.Environment != "" {
		q.addSame(envCond, f.Environment)
	}
	if f.Service != "" {
		q.add("service = ?", f.Service)
	}
	if f.NodeID != "" {
		// What the server itself raised, and alerts about the services on it.
		q.addSame(`(node_id = $%[1]d OR (service <> '' AND (project, environment, service) IN
			(SELECT p.name, e.name, s.name FROM services s JOIN environments e ON e.id = s.environment_id
			 JOIN projects p ON p.id = e.project_id WHERE s.node_id = $%[1]d)))`, f.NodeID)
	}
	sql := q.sql(`SELECT started_at, project, environment, service, node_id, rule, subject, message, firing, resolved_at, id
		FROM alerts`, "started_at", f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		ev := TimelineEvent{Kind: EventAlert}
		var rule, subject string
		var firing bool
		var id int64
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &ev.NodeID, &rule, &subject, &ev.Message, &firing, &ev.Until, &id); err != nil {
			return ev, err
		}
		if ev.Environment == "" && ev.Project != "" {
			ev.Environment = DefaultEnvironment
		}
		ev.Number = int(id)
		ev.Title = subject
		ev.Status = "resolved"
		if firing {
			ev.Status, ev.Until = "firing", nil
		}
		ev.Changes = []string{rule}
		return ev, nil
	})
}

func (s *PostgresStore) timelineBackups(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := serviceScope(f)
	q.where = append(q.where, `((x.status = 'failed' AND x.kind IN ('backup', 'drill', 'base'))
		OR (x.kind IN ('restore', 'pitr') AND x.status IN ('succeeded', 'failed')))`)
	at := "coalesce(x.finished_at, x.created_at)"
	sql := q.sql(`SELECT `+at+`, p.name, e.name, s.name, coalesce(s.node_id, ''), x.number, x.kind, x.status,
		coalesce(x.restore_of, 0), x.message FROM backups x`+serviceJoin, at, f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		var ev TimelineEvent
		var kind, status string
		var of int
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &ev.NodeID, &ev.Number, &kind, &status, &of, &ev.Message); err != nil {
			return ev, err
		}
		ev.Kind, ev.Status = EventBackup, "failed"
		switch BackupKind(kind) {
		case KindBackup:
			ev.Title = fmt.Sprintf("Backup #%d failed", ev.Number)
		case KindDrill:
			ev.Title = fmt.Sprintf("Restore drill #%d failed", ev.Number)
		case KindBase:
			ev.Title = fmt.Sprintf("Base backup #%d failed", ev.Number)
		case KindRestore:
			ev.Kind, ev.Title = EventRestore, fmt.Sprintf("Restored backup #%d", of)
		case KindPITR:
			ev.Kind, ev.Title = EventRestore, "Point-in-time restore finished"
		}
		if ev.Kind == EventRestore {
			ev.Status = deployEventStatus(status)
			if status == string(BackupFailed) {
				ev.Title = strings.Replace(strings.Replace(ev.Title, "Restored backup", "Restore of backup", 1), "finished", "failed", 1)
				if !strings.HasSuffix(ev.Title, "failed") {
					ev.Title += " failed"
				}
			}
		}
		return ev, nil
	})
}

func (s *PostgresStore) timelineMoves(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	node := f.NodeID
	f.NodeID = ""
	q := serviceScope(f)
	if node != "" {
		q.addSame("(x.from_node = $%[1]d OR x.to_node = $%[1]d)", node)
	}
	q.where = append(q.where, "x.finished_at IS NOT NULL")
	sql := q.sql(`SELECT x.finished_at, p.name, e.name, s.name, x.to_node, x.number, x.status, x.message,
		coalesce(nf.hostname, x.from_node), coalesce(nt.hostname, x.to_node) FROM service_moves x`+serviceJoin+`
		LEFT JOIN nodes nf ON nf.id = x.from_node LEFT JOIN nodes nt ON nt.id = x.to_node`, "x.finished_at", f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		ev := TimelineEvent{Kind: EventMove, Status: "ok"}
		var status, from, to string
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &ev.NodeID, &ev.Number, &status, &ev.Message, &from, &to); err != nil {
			return ev, err
		}
		ev.Title = fmt.Sprintf("Moved from %s to %s", from, to)
		if MoveStatus(status) == MoveFailed {
			ev.Status, ev.Title = "failed", fmt.Sprintf("Move from %s to %s failed", from, to)
		}
		return ev, nil
	})
}

func (s *PostgresStore) timelineCron(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := serviceScope(f)
	q.where = append(q.where, "r.status IN ('failed', 'timed_out', 'missed')")
	at := "coalesce(r.finished_at, r.created_at)"
	sql := q.sql(`SELECT `+at+`, p.name, e.name, s.name, coalesce(r.node_id, s.node_id, ''), r.number, x.name, r.status, r.message
		FROM cron_runs r JOIN cron_jobs x ON x.id = r.job_id`+serviceJoin, at, f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		ev := TimelineEvent{Kind: EventCron, Status: "failed"}
		var job, status string
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &ev.NodeID, &ev.Number, &job, &status, &ev.Message); err != nil {
			return ev, err
		}
		what := map[string]string{"failed": "failed", "timed_out": "timed out", "missed": "was missed"}[status]
		ev.Title = fmt.Sprintf("Cron job %s run #%d %s", job, ev.Number, what)
		return ev, nil
	})
}

func (s *PostgresStore) timelineAI(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := &timelineQuery{}
	f.inProject(q, "p.name")
	if f.Environment != "" {
		q.add("e.name = ?", f.Environment)
	}
	if f.Service != "" {
		q.add("x.service = ?", f.Service)
	}
	q.where = append(q.where, "x.status IN ('succeeded', 'failed', 'undone')")
	at := "coalesce(x.finished_at, x.created_at)"
	sql := q.sql(`SELECT `+at+`, p.name, e.name, x.service, x.id, x.summary, x.status, x.steps, x.decided_by, x.auto
		FROM ai_plans x JOIN environments e ON e.id = x.environment_id JOIN projects p ON p.id = e.project_id`, at, f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		ev := TimelineEvent{Kind: EventAI}
		var id int64
		var status string
		var steps []byte
		var auto bool
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &id, &ev.Message, &status, &steps, &ev.Actor, &auto); err != nil {
			return ev, err
		}
		ev.Number = int(id)
		ev.Title = fmt.Sprintf("AI plan #%d ran", id)
		ev.Status = "ok"
		switch status {
		case "failed":
			ev.Title, ev.Status = fmt.Sprintf("AI plan #%d failed", id), "failed"
		case "undone":
			ev.Title = fmt.Sprintf("AI plan #%d was undone", id)
		}
		var parsed []struct {
			Tool string `json:"tool"`
		}
		if json.Unmarshal(steps, &parsed) == nil {
			for _, st := range parsed {
				if st.Tool != "" {
					ev.Changes = append(ev.Changes, st.Tool)
				}
			}
		}
		if auto && ev.Actor != "" {
			ev.Actor = "policy " + ev.Actor
		}
		return ev, nil
	})
}

func (s *PostgresStore) timelineAudit(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := &timelineQuery{}
	f.inProject(q, "project")
	if f.Environment != "" {
		q.addSame(envCond, f.Environment)
	}
	if f.Service != "" {
		q.add("target = ?", f.Service)
	}
	actions := make([]string, 0, len(timelineActions))
	for a := range timelineActions {
		actions = append(actions, a)
	}
	q.add("action = ANY(?)", actions)
	// A change held for review has not happened yet.
	q.where = append(q.where, "status BETWEEN 200 AND 299", "NOT (action IN ('shared.set', 'changes.copy') AND coalesce(details::jsonb->>'held', '') = 'true')")
	sql := q.sql(`SELECT at, project, environment, target, action, actor_kind, actor, token, address, details FROM audit_log`, "at", f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		ev := TimelineEvent{Kind: EventAction, Status: "ok"}
		var action, kind, actor, token, details string
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &action, &kind, &actor, &token, &ev.Address, &details); err != nil {
			return ev, err
		}
		if ev.Environment == "" {
			ev.Environment = DefaultEnvironment
		}
		title := timelineActions[action]
		if strings.Contains(title, "%s") {
			title = fmt.Sprintf(title, ev.Service)
		}
		ev.Title = title
		ev.Actor = ActorLabel(kind, actor, token)
		if !strings.HasPrefix(action, "service.") && !strings.HasPrefix(action, "backup.") && !strings.HasPrefix(action, "database.") &&
			!strings.HasPrefix(action, "pitr.") && !strings.HasPrefix(action, "drill.") && !strings.HasPrefix(action, "cron.") {
			ev.Service = "" // the target is not a service
		}
		return ev, nil
	})
}

// ActorLabel names who did something as the timeline shows it: an email,
// with the API token used, or slipd.
func ActorLabel(kind, actor, token string) string {
	switch {
	case kind == ActorSystem:
		return "slipd"
	case token != "":
		return fmt.Sprintf("%s (token %s)", actor, token)
	}
	return actor
}

// timelineCI are the commits that wait for CI, and those it refused. Neither
// is a failed deploy: nothing was deployed.
func (s *PostgresStore) timelineCI(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := serviceScope(f)
	q.where = append(q.where, "x.status IN ('waiting', 'ci_failed')")
	at := "coalesce(x.finished_at, x.created_at)"
	sql := q.sql(`SELECT `+at+`, p.name, e.name, s.name, coalesce(s.node_id, ''), x.number, x.status, x.commit, x.title, x.message, x.ci_url
		FROM builds x`+serviceJoin, at, f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		ev := TimelineEvent{Kind: EventCI}
		var status, commit, title, message string
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &ev.NodeID, &ev.Number, &status, &commit, &title, &message, &ev.URL); err != nil {
			return ev, err
		}
		ev.Status, ev.Message = status, message
		if BuildStatus(status) == BuildWaiting {
			ev.Title = "Waiting for CI of " + clip(commit, 7)
		} else {
			ev.Title = "CI failed for " + clip(commit, 7) + ", not deployed"
		}
		if title != "" {
			ev.Message = strings.TrimSuffix(title+": "+message, ": ")
		}
		return ev, nil
	})
}
