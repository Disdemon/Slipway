package state

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/cron"
)

// Cron jobs: see docs/adr/0033-cron-jobs.md.

// Overlap policies: what a run that is due does while the job's last run is
// still going.
const (
	OverlapSkip    = "skip"
	OverlapQueue   = "queue"
	OverlapReplace = "replace"
)

// Cron run triggers.
const (
	CronSchedule = "schedule"
	CronManual   = "manual"
	CronRetry    = "retry"
)

// CronRunStatus is how far a run has got.
type CronRunStatus string

// Cron run statuses.
const (
	CronQueued    CronRunStatus = "queued"
	CronRunning   CronRunStatus = "running"
	CronSucceeded CronRunStatus = "succeeded"
	CronFailed    CronRunStatus = "failed"
	CronTimedOut  CronRunStatus = "timed_out"
	// CronSkipped is a run that was due while the last one still ran.
	CronSkipped CronRunStatus = "skipped"
	// CronMissed is a run that never started: slipd was not running when it
	// was due, or its server did not start it.
	CronMissed CronRunStatus = "missed"
	// CronCancelled is a run a newer one replaced, or that was stopped.
	CronCancelled CronRunStatus = "cancelled"
)

// Done reports whether the run has finished, or never will start.
func (s CronRunStatus) Done() bool { return s != CronQueued && s != CronRunning }

// Limits on cron jobs.
const (
	MaxCronJobs           = 20
	DefaultCronTimeout    = 3600
	MinCronTimeout        = 60
	MaxCronTimeout        = 86400
	MaxCronRetries        = 5
	MaxCronCommand        = 4096
	MaxCronOutput         = 256 << 10
	cronRunsListed        = 100
	cronMissedMessageTime = "2006-01-02 15:04 MST"
)

// CronJob is a command a service runs on a schedule.
type CronJob struct {
	ID        string `json:"-"`
	ServiceID string `json:"-"`
	Name      string `json:"name"`
	Schedule  string `json:"schedule"`
	// Timezone is the IANA zone the schedule is read in.
	Timezone string `json:"timezone"`
	Command  string `json:"command"`
	Overlap  string `json:"overlap"`
	// TimeoutSeconds is how long a run may take before it is stopped.
	TimeoutSeconds int  `json:"timeout_seconds"`
	Retries        int  `json:"retries"`
	Enabled        bool `json:"enabled"`
	// NextAt is when the schedule next fires; nil while the job is off.
	NextAt    *time.Time `json:"-"`
	LastRun   *CronRun   `json:"last_run,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

var cronNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// Normalized checks a job and fills in its defaults.
func (j CronJob) Normalized() (CronJob, error) {
	j.Name = strings.TrimSpace(j.Name)
	j.Command = strings.TrimSpace(j.Command)
	j.Overlap = strings.TrimSpace(j.Overlap)
	if !cronNameRe.MatchString(j.Name) {
		return j, errors.New("a cron job's name is up to 40 lowercase letters, digits and dashes, such as nightly-report")
	}
	sched, err := cron.Parse(j.Schedule, j.Timezone)
	if err != nil {
		return j, err
	}
	j.Schedule = sched.String()
	j.Timezone = sched.Location().String()
	switch {
	case j.Command == "":
		return j, errors.New("give the command to run, such as php artisan schedule:run")
	case len(j.Command) > MaxCronCommand || !utf8.ValidString(j.Command) || strings.ContainsRune(j.Command, 0):
		return j, fmt.Errorf("the command is longer than %d bytes or not text", MaxCronCommand)
	}
	switch j.Overlap {
	case "":
		j.Overlap = OverlapSkip
	case OverlapSkip, OverlapQueue, OverlapReplace:
	default:
		return j, fmt.Errorf("overlap is skip, queue or replace, not %q", j.Overlap)
	}
	if j.TimeoutSeconds == 0 {
		j.TimeoutSeconds = DefaultCronTimeout
	}
	if j.TimeoutSeconds < MinCronTimeout || j.TimeoutSeconds > MaxCronTimeout {
		return j, fmt.Errorf("the timeout is from %d seconds to %d hours", MinCronTimeout, MaxCronTimeout/3600)
	}
	if j.Retries < 0 || j.Retries > MaxCronRetries {
		return j, fmt.Errorf("retries are 0 to %d", MaxCronRetries)
	}
	return j, nil
}

// next is when the job's schedule fires after t, or nil while it is off.
func (j CronJob) next(t time.Time) *time.Time {
	if !j.Enabled {
		return nil
	}
	sched, err := cron.Parse(j.Schedule, j.Timezone)
	if err != nil {
		return nil
	}
	n := sched.Next(t)
	if n.IsZero() {
		return nil
	}
	return &n
}

// CronRun is one run of a cron job.
type CronRun struct {
	JobID   string        `json:"-"`
	Number  int           `json:"number"`
	Trigger string        `json:"trigger"`
	Attempt int           `json:"attempt"`
	Status  CronRunStatus `json:"status"`
	Command string        `json:"command"`
	// TimeoutSeconds is the job's timeout when the run was made.
	TimeoutSeconds int        `json:"timeout_seconds"`
	NodeID         string     `json:"node_id,omitempty"`
	ScheduledFor   *time.Time `json:"scheduled_for,omitempty"`
	// NotBefore is when the run may start: a retry waits.
	NotBefore  time.Time  `json:"-"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	Message    string     `json:"message,omitempty"`
	// HeldAt and ReleasedAt bound the time the run waited for the pre-deploy
	// command of deploy HeldDeploy; Hold says so for people. A run skipped
	// because another was waiting has HeldDeploy and no HeldAt.
	HeldAt     *time.Time `json:"held_at,omitempty"`
	ReleasedAt *time.Time `json:"released_at,omitempty"`
	HeldDeploy int        `json:"held_deploy,omitempty"`
	Hold       string     `json:"hold,omitempty"`
	// HoldExpired is set when it waited as long as it may.
	HoldExpired bool `json:"-"`
	// Output is the end of what the run printed. Lists leave it out.
	Output    string    `json:"output,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// CronRunJob is a run a node is to run.
type CronRunJob struct {
	JobID     string
	ServiceID string
	// Job is the job's name.
	Job      string
	Number   int
	Workload string
	Command  string
	Timeout  time.Duration
	// NotBefore is when the run may start.
	NotBefore time.Time
	// Queued is true until a node has reported the run; the hold fields say
	// whether it waits for a pre-deploy command.
	Queued      bool
	HeldAt      *time.Time
	ReleasedAt  *time.Time
	HoldExpired bool
}

// CronRunUpdate is what a node reports about a run.
type CronRunUpdate struct {
	Status    CronRunStatus
	ExitCode  *int
	Message   string
	Output    string
	StartedAt *time.Time
}

// CronRunOutcome is what recording a node's report of a run did.
type CronRunOutcome struct {
	Service Service
	Job     CronJob
	Run     CronRun
	// Settled is true when the run has just finished; Change then names
	// the node.
	Settled bool
	// Retry is the run queued to try again, if there is one.
	Retry  *CronRun
	Change Change
}

// CronPlan is what the scheduler found due for a job: Due is the scheduled
// time it handled, as the job's next_at read; RunAt is set when a run is to
// start now; Missed counts the scheduled times that passed unhandled, from
// MissedFrom to MissedTo; Next is when the schedule fires next.
type CronPlan struct {
	Due        time.Time
	RunAt      *time.Time
	Missed     int
	MissedFrom time.Time
	MissedTo   time.Time
	Next       *time.Time
}

// CronScheduled is what carrying out a plan did.
type CronScheduled struct {
	Service Service
	Job     CronJob
	// Runs are the runs made: a missed one, then the due one.
	Runs   []CronRun
	Change Change
}

// CronAlert is a job whose newest finished run alerts.
type CronAlert struct {
	Service Service
	Job     CronJob
	Run     CronRun
}

const cronJobCols = `j.id, j.service_id, j.name, j.schedule, j.timezone, j.command, j.overlap, j.timeout_seconds,
	j.retries, j.enabled, j.next_at, j.created_at, j.updated_at`

func scanCronJob(row pgx.Row) (CronJob, error) {
	var j CronJob
	err := row.Scan(&j.ID, &j.ServiceID, &j.Name, &j.Schedule, &j.Timezone, &j.Command, &j.Overlap, &j.TimeoutSeconds,
		&j.Retries, &j.Enabled, &j.NextAt, &j.CreatedAt, &j.UpdatedAt)
	return j, err
}

// cronRunCols leaves out the output; cronRunColsOutput has it.
const cronRunCols = `r.job_id, r.number, r.trigger, r.attempt, r.status, r.command, r.timeout_seconds,
	coalesce(r.node_id, '') AS node_id, r.scheduled_for, r.not_before, r.started_at, r.finished_at, r.exit_code, r.message, '',
	r.held_at, r.released_at, coalesce(r.held_deploy, 0) AS held_deploy, r.hold_note, r.hold_expired`

const cronRunColsOutput = `r.job_id, r.number, r.trigger, r.attempt, r.status, r.command, r.timeout_seconds,
	coalesce(r.node_id, '') AS node_id, r.scheduled_for, r.not_before, r.started_at, r.finished_at, r.exit_code, r.message, r.output,
	r.held_at, r.released_at, coalesce(r.held_deploy, 0) AS held_deploy, r.hold_note, r.hold_expired`

func scanCronRun(row pgx.Row) (CronRun, error) {
	var r CronRun
	var status string
	err := row.Scan(&r.JobID, &r.Number, &r.Trigger, &r.Attempt, &status, &r.Command, &r.TimeoutSeconds,
		&r.NodeID, &r.ScheduledFor, &r.NotBefore, &r.StartedAt, &r.FinishedAt, &r.ExitCode, &r.Message, &r.Output,
		&r.HeldAt, &r.ReleasedAt, &r.HeldDeploy, &r.Hold, &r.HoldExpired)
	r.Status = CronRunStatus(status)
	return r, err
}

// cronService finds a service that may have cron jobs.
func (s *PostgresStore) cronService(ctx context.Context, q querier, project, env, name string, lock bool) (Service, error) {
	svc, err := s.getService(ctx, q, project, environmentName(env), name, lock)
	if err != nil {
		return svc, err
	}
	if svc.Database != nil {
		return svc, kindError(ErrInvalid, fmt.Errorf("%s is a database; its backups run on their own schedule", svc.Label()))
	}
	return svc, nil
}

func (s *PostgresStore) cronJob(ctx context.Context, q querier, serviceID, name string, lock bool) (CronJob, error) {
	sql := "SELECT " + cronJobCols + " FROM cron_jobs j WHERE j.service_id = $1 AND j.name = $2"
	if lock {
		sql += " FOR UPDATE"
	}
	j, err := scanCronJob(q.QueryRow(ctx, sql, serviceID, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return j, kindError(ErrNotFound, fmt.Errorf("there is no cron job %q", name))
	}
	return j, err
}

// CreateCronJob implements Store.
func (s *PostgresStore) CreateCronJob(ctx context.Context, project, env, service string, j CronJob, now time.Time) (CronJob, error) {
	j, err := j.Normalized()
	if err != nil {
		return j, kindError(ErrInvalid, err)
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		svc, err := s.cronService(ctx, tx, project, env, service, true)
		if err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM cron_jobs WHERE service_id = $1", svc.ID).Scan(&count); err != nil {
			return err
		}
		if count >= MaxCronJobs {
			return kindError(ErrInvalid, fmt.Errorf("%s has %d cron jobs, the most it may have", svc.Label(), MaxCronJobs))
		}
		j.ID, j.ServiceID, j.CreatedAt, j.UpdatedAt = newID("cron"), svc.ID, now, now
		j.NextAt = j.next(now)
		_, err = tx.Exec(ctx,
			`INSERT INTO cron_jobs (id, service_id, name, schedule, timezone, command, overlap, timeout_seconds, retries,
			   enabled, next_at, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12)`,
			j.ID, j.ServiceID, j.Name, j.Schedule, j.Timezone, j.Command, j.Overlap, j.TimeoutSeconds, j.Retries,
			j.Enabled, j.NextAt, now)
		if isUniqueViolation(err) {
			return kindError(ErrConflict, fmt.Errorf("%s already has a cron job %q", svc.Label(), j.Name))
		}
		return err
	})
	return j, err
}

// UpdateCronJob implements Store: change applies the update to the job as
// it is. A changed schedule, time zone or switch counts from now.
func (s *PostgresStore) UpdateCronJob(ctx context.Context, project, env, service, name string, change func(CronJob) CronJob, now time.Time) (CronJob, error) {
	var j CronJob
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		svc, err := s.cronService(ctx, tx, project, env, service, false)
		if err != nil {
			return err
		}
		old, err := s.cronJob(ctx, tx, svc.ID, name, true)
		if err != nil {
			return err
		}
		j = change(old)
		j.ID, j.ServiceID, j.Name, j.CreatedAt = old.ID, old.ServiceID, old.Name, old.CreatedAt
		if j, err = j.Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		j.UpdatedAt = now
		j.NextAt = old.NextAt
		if j.Schedule != old.Schedule || j.Timezone != old.Timezone || j.Enabled != old.Enabled || old.NextAt == nil {
			j.NextAt = j.next(now)
		}
		_, err = tx.Exec(ctx,
			`UPDATE cron_jobs SET schedule = $2, timezone = $3, command = $4, overlap = $5, timeout_seconds = $6,
			   retries = $7, enabled = $8, next_at = $9, updated_at = $10 WHERE id = $1`,
			j.ID, j.Schedule, j.Timezone, j.Command, j.Overlap, j.TimeoutSeconds, j.Retries, j.Enabled, j.NextAt, now)
		return err
	})
	return j, err
}

// DeleteCronJob implements Store. Its runs go with it, and the node stops a
// running one.
func (s *PostgresStore) DeleteCronJob(ctx context.Context, project, env, service, name string) (Change, error) {
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		svc, err := s.cronService(ctx, tx, project, env, service, false)
		if err != nil {
			return err
		}
		j, err := s.cronJob(ctx, tx, svc.ID, name, true)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx,
			"SELECT DISTINCT coalesce(node_id, $2) FROM cron_runs WHERE job_id = $1 AND status IN ('queued', 'running')",
			j.ID, svc.NodeID)
		if err != nil {
			return err
		}
		nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, n := range nodes {
			if n != "" {
				change.Nodes = append(change.Nodes, n)
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM cron_jobs WHERE id = $1", j.ID); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, err
}

// ListCronJobs implements Store, by name, each with its newest run.
func (s *PostgresStore) ListCronJobs(ctx context.Context, project, env, service string) ([]CronJob, error) {
	svc, err := s.cronService(ctx, s.pool, project, env, service, false)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, "SELECT "+cronJobCols+" FROM cron_jobs j WHERE j.service_id = $1 ORDER BY j.name", svc.ID)
	if err != nil {
		return nil, err
	}
	jobs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CronJob, error) { return scanCronJob(row) })
	if err != nil {
		return nil, err
	}
	for i := range jobs {
		r, err := scanCronRun(s.pool.QueryRow(ctx,
			"SELECT "+cronRunCols+" FROM cron_runs r WHERE r.job_id = $1 ORDER BY r.number DESC LIMIT 1", jobs[i].ID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		jobs[i].LastRun = &r
	}
	return jobs, nil
}

// GetCronJob implements Store.
func (s *PostgresStore) GetCronJob(ctx context.Context, project, env, service, name string) (CronJob, error) {
	svc, err := s.cronService(ctx, s.pool, project, env, service, false)
	if err != nil {
		return CronJob{}, err
	}
	return s.cronJob(ctx, s.pool, svc.ID, name, false)
}

// ListCronRuns implements Store: a job's newest runs, without their output.
func (s *PostgresStore) ListCronRuns(ctx context.Context, project, env, service, name string) ([]CronRun, error) {
	j, err := s.GetCronJob(ctx, project, env, service, name)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, "SELECT "+cronRunCols+" FROM cron_runs r WHERE r.job_id = $1 ORDER BY r.number DESC LIMIT $2",
		j.ID, cronRunsListed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CronRun, error) { return scanCronRun(row) })
}

// GetCronRun implements Store: a run with its output.
func (s *PostgresStore) GetCronRun(ctx context.Context, project, env, service, name string, number int) (CronRun, error) {
	j, err := s.GetCronJob(ctx, project, env, service, name)
	if err != nil {
		return CronRun{}, err
	}
	r, err := scanCronRun(s.pool.QueryRow(ctx, "SELECT "+cronRunColsOutput+" FROM cron_runs r WHERE r.job_id = $1 AND r.number = $2",
		j.ID, number))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, kindError(ErrNotFound, fmt.Errorf("cron job %q has no run #%d", name, number))
	}
	return r, err
}

// RunCronJob implements Store: a run now, by hand. With the skip policy it
// fails with ErrConflict while a run is going.
func (s *PostgresStore) RunCronJob(ctx context.Context, project, env, service, name string, now time.Time) (CronRun, Change, error) {
	var run CronRun
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		svc, err := s.cronService(ctx, tx, project, env, service, false)
		if err != nil {
			return err
		}
		j, err := s.cronJob(ctx, tx, svc.ID, name, true)
		if err != nil {
			return err
		}
		if svc.NodeID == "" {
			return kindError(ErrInvalid, fmt.Errorf("%s is not running on a server yet; deploy it first", svc.Label()))
		}
		runs, ch, err := s.startCronRun(ctx, tx, svc, j, CronManual, nil, now)
		if err != nil {
			return err
		}
		run, change = runs[len(runs)-1], ch
		return nil
	})
	return run, change, err
}

// startCronRun makes a run of a job that is due or asked for, by its
// overlap policy; the job's row is locked. It returns the runs it made, the
// new one last.
func (s *PostgresStore) startCronRun(ctx context.Context, tx pgx.Tx, svc Service, j CronJob, trigger string, scheduled *time.Time, now time.Time) ([]CronRun, Change, error) {
	var change Change
	var active []int
	rows, err := tx.Query(ctx, "SELECT number FROM cron_runs WHERE job_id = $1 AND status IN ('queued', 'running') ORDER BY number", j.ID)
	if err != nil {
		return nil, change, err
	}
	if active, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		return nil, change, err
	}
	// The one of them that waits for a pre-deploy command, if one does.
	var held CronRun
	err = tx.QueryRow(ctx,
		`SELECT number, held_at, held_deploy, hold_note FROM cron_runs
		 WHERE job_id = $1 AND status = 'queued' AND held_at IS NOT NULL AND released_at IS NULL
		 ORDER BY number LIMIT 1`, j.ID).Scan(&held.Number, &held.HeldAt, &held.HeldDeploy, &held.Hold)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, change, err
	}
	run := CronRun{JobID: j.ID, Trigger: trigger, Attempt: 1, Status: CronQueued, Command: j.Command,
		TimeoutSeconds: j.TimeoutSeconds, ScheduledFor: scheduled, NotBefore: now, CreatedAt: now}
	if err := tx.QueryRow(ctx, "SELECT coalesce(max(number), 0) + 1 FROM cron_runs WHERE job_id = $1", j.ID).Scan(&run.Number); err != nil {
		return nil, change, err
	}
	switch {
	case svc.NodeID == "":
		run.Status, run.FinishedAt = CronFailed, &now
		run.Message = svc.Label() + " is not running on a server"
	case len(active) > 0 && j.Overlap == OverlapSkip:
		going := "still going"
		if held.Number == active[0] {
			going = waitingNote(held.HeldDeploy)
		}
		if trigger == CronManual {
			return nil, change, kindError(ErrConflict, fmt.Errorf("run #%d of %q is %s; wait for it, or set the job's overlap to queue or replace", active[0], j.Name, going))
		}
		run.Status, run.FinishedAt = CronSkipped, &now
		run.Message = fmt.Sprintf("run #%d was still going", active[0])
		if held.Number == active[0] {
			// The waiting run is late, not missed, so this does not alert.
			run.Message, run.HeldDeploy = fmt.Sprintf("run #%d was %s", active[0], going), held.HeldDeploy
		}
	case len(active) > 0 && j.Overlap == OverlapReplace:
		nodes, err := cancelCronRuns(ctx, tx, j.ID, fmt.Sprintf("replaced by run #%d", run.Number), now)
		if err != nil {
			return nil, change, err
		}
		change.Nodes = append(change.Nodes, nodes...)
		// It goes on waiting where the replaced one did, for no longer.
		run.HeldAt, run.HeldDeploy, run.Hold = held.HeldAt, held.HeldDeploy, held.Hold
	}
	if err := insertCronRun(ctx, tx, run); err != nil {
		return nil, change, err
	}
	if run.Status == CronQueued {
		change.Nodes = appendNode(change.Nodes, svc.NodeID)
	}
	return []CronRun{run}, change, bumpNodes(ctx, tx, change.Nodes)
}

func appendNode(nodes []string, id string) []string {
	for _, n := range nodes {
		if n == id {
			return nodes
		}
	}
	if id == "" {
		return nodes
	}
	return append(nodes, id)
}

func insertCronRun(ctx context.Context, tx pgx.Tx, r CronRun) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO cron_runs (job_id, number, trigger, attempt, status, command, timeout_seconds, scheduled_for,
		   not_before, finished_at, message, created_at, held_at, held_deploy, hold_note)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, nullif($14, 0), $15)`,
		r.JobID, r.Number, r.Trigger, r.Attempt, r.Status, r.Command, r.TimeoutSeconds, r.ScheduledFor,
		r.NotBefore, r.FinishedAt, r.Message, r.CreatedAt, r.HeldAt, r.HeldDeploy, r.Hold)
	return err
}

// cancelCronRuns cancels a job's active runs and returns the nodes running
// them.
func cancelCronRuns(ctx context.Context, tx pgx.Tx, jobID, message string, now time.Time) ([]string, error) {
	rows, err := tx.Query(ctx,
		`UPDATE cron_runs SET status = 'cancelled', finished_at = $2, message = $3,
		   released_at = CASE WHEN held_at IS NULL THEN released_at ELSE coalesce(released_at, $2) END,
		   hold_note = replace(hold_note, 'waiting for', 'was waiting for')
		 WHERE job_id = $1 AND status IN ('queued', 'running') RETURNING coalesce(node_id, '')`, jobID, now, message)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	var nodes []string
	for _, id := range ids {
		nodes = appendNode(nodes, id)
	}
	return nodes, err
}

// DueCronJobs implements Store: the jobs that are on and whose schedule
// fired by now.
func (s *PostgresStore) DueCronJobs(ctx context.Context, now time.Time) ([]CronJob, error) {
	rows, err := s.pool.Query(ctx,
		"SELECT "+cronJobCols+" FROM cron_jobs j WHERE j.enabled AND j.next_at <= $1 ORDER BY j.next_at, j.id LIMIT 500", now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CronJob, error) { return scanCronJob(row) })
}

// ScheduleCronJob implements Store: it carries out what the scheduler
// planned for a job, unless the job changed since it was read.
func (s *PostgresStore) ScheduleCronJob(ctx context.Context, jobID string, plan CronPlan, now time.Time) (CronScheduled, error) {
	var out CronScheduled
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		j, err := scanCronJob(tx.QueryRow(ctx, "SELECT "+cronJobCols+" FROM cron_jobs j WHERE j.id = $1 FOR UPDATE", jobID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !j.Enabled || j.NextAt == nil || !j.NextAt.Equal(plan.Due) {
			return nil // changed meanwhile
		}
		svc, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", j.ServiceID))
		if err != nil {
			return err
		}
		out.Service, out.Job = svc, j
		if plan.Missed > 0 {
			missed := CronRun{JobID: j.ID, Trigger: CronSchedule, Attempt: 1, Status: CronMissed, Command: j.Command,
				TimeoutSeconds: j.TimeoutSeconds, ScheduledFor: &plan.MissedFrom, NotBefore: now, FinishedAt: &now, CreatedAt: now}
			missed.Message = "slipd was not running when it was due"
			if plan.Missed > 1 {
				missed.Message = fmt.Sprintf("slipd was not running for %d scheduled runs, from %s to %s", plan.Missed,
					plan.MissedFrom.UTC().Format(cronMissedMessageTime), plan.MissedTo.UTC().Format(cronMissedMessageTime))
			}
			if err := tx.QueryRow(ctx, "SELECT coalesce(max(number), 0) + 1 FROM cron_runs WHERE job_id = $1", j.ID).Scan(&missed.Number); err != nil {
				return err
			}
			if err := insertCronRun(ctx, tx, missed); err != nil {
				return err
			}
			out.Runs = append(out.Runs, missed)
		}
		if plan.RunAt != nil {
			runs, change, err := s.startCronRun(ctx, tx, svc, j, CronSchedule, plan.RunAt, now)
			if err != nil {
				return err
			}
			out.Runs, out.Change = append(out.Runs, runs...), change
		}
		out.Job.NextAt = plan.Next
		_, err = tx.Exec(ctx, "UPDATE cron_jobs SET next_at = $2 WHERE id = $1", j.ID, plan.Next)
		return err
	})
	return out, err
}

// cronActive picks a job's runs that a node runs: a running one on the
// node that started it, and the job's first queued one on the node of its
// service.
const cronActive = `FROM cron_runs r JOIN cron_jobs j ON j.id = r.job_id JOIN services s ON s.id = j.service_id
	WHERE ((r.status = 'running' AND r.node_id = $1)
	   OR (r.status = 'queued' AND s.node_id = $1 AND NOT EXISTS (SELECT 1 FROM cron_runs o
	         WHERE o.job_id = r.job_id AND o.number < r.number AND o.status IN ('queued', 'running'))))`

// ActiveCronRuns implements Store.
func (s *PostgresStore) ActiveCronRuns(ctx context.Context, nodeID string) ([]CronRunJob, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT r.job_id, j.name, r.number, s.workload, r.command, r.timeout_seconds, r.not_before,
		   r.status = 'queued', r.held_at, r.released_at, r.hold_expired, j.service_id `+cronActive+`
		 ORDER BY r.not_before, r.job_id, r.number`, nodeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (CronRunJob, error) {
		var r CronRunJob
		var timeout int
		err := row.Scan(&r.JobID, &r.Job, &r.Number, &r.Workload, &r.Command, &timeout, &r.NotBefore,
			&r.Queued, &r.HeldAt, &r.ReleasedAt, &r.HoldExpired, &r.ServiceID)
		r.Timeout = time.Duration(timeout) * time.Second
		return r, err
	})
}

// cronRetryDelay is how long the nth retry waits: 30s, 1m, 2m, then up to
// 10m.
func cronRetryDelay(attempt int) time.Duration {
	d := 30 * time.Second << max(attempt-1, 0)
	return min(d, 10*time.Minute)
}

// UpdateCronRun implements Store. A finished run is not changed again.
func (s *PostgresStore) UpdateCronRun(ctx context.Context, nodeID, jobID string, number int, upd CronRunUpdate, now time.Time) (CronRunOutcome, error) {
	var out CronRunOutcome
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		r, err := scanCronRun(tx.QueryRow(ctx, "SELECT "+cronRunColsOutput+" "+cronActive+" AND r.job_id = $2 AND r.number = $3 FOR UPDATE OF r",
			nodeID, jobID, number))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound // finished, gone, or not this node's
		}
		if err != nil {
			return err
		}
		j, err := scanCronJob(tx.QueryRow(ctx, "SELECT "+cronJobCols+" FROM cron_jobs j WHERE j.id = $1", jobID))
		if err != nil {
			return err
		}
		if out.Service, err = s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", j.ServiceID)); err != nil {
			return err
		}
		out.Job = j
		if upd.Status == CronQueued || upd.Status == "" {
			out.Run = r
			return nil
		}
		r.Status, r.NodeID = upd.Status, nodeID
		if r.StartedAt == nil {
			r.StartedAt = &now
			if upd.StartedAt != nil {
				r.StartedAt = upd.StartedAt
			}
		}
		if r.Status.Done() {
			r.FinishedAt, r.ExitCode, r.Message = &now, upd.ExitCode, upd.Message
			r.Output = TrimOutput(upd.Output)
			out.Settled = true
			out.Change.Nodes = []string{nodeID}
		}
		// A run the node has started waits no more.
		released, _, err := releaseCronHold(ctx, tx, jobID, number, false, now)
		if err != nil {
			return err
		}
		if released {
			if err := tx.QueryRow(ctx, "SELECT released_at, hold_note FROM cron_runs WHERE job_id = $1 AND number = $2",
				jobID, number).Scan(&r.ReleasedAt, &r.Hold); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx,
			`UPDATE cron_runs SET status = $3, node_id = $4, started_at = $5, finished_at = $6, exit_code = $7,
			   message = $8, output = $9 WHERE job_id = $1 AND number = $2`,
			jobID, number, r.Status, nodeID, r.StartedAt, r.FinishedAt, r.ExitCode, r.Message, r.Output); err != nil {
			return err
		}
		out.Run = r
		if !out.Settled {
			return nil
		}
		// The job's next queued run waits from now, not from when it was
		// queued.
		if _, err := tx.Exec(ctx, "UPDATE cron_runs SET not_before = greatest(not_before, $2) WHERE job_id = $1 AND status = 'queued'",
			jobID, now); err != nil {
			return err
		}
		if (r.Status == CronFailed || r.Status == CronTimedOut) && r.Attempt <= j.Retries {
			retry := CronRun{JobID: j.ID, Trigger: CronRetry, Attempt: r.Attempt + 1, Status: CronQueued, Command: j.Command,
				TimeoutSeconds: j.TimeoutSeconds, ScheduledFor: r.ScheduledFor, NotBefore: now.Add(cronRetryDelay(r.Attempt)), CreatedAt: now}
			if err := tx.QueryRow(ctx, "SELECT coalesce(max(number), 0) + 1 FROM cron_runs WHERE job_id = $1", j.ID).Scan(&retry.Number); err != nil {
				return err
			}
			if err := insertCronRun(ctx, tx, retry); err != nil {
				return err
			}
			out.Retry = &retry
			out.Change.Nodes = appendNode(out.Change.Nodes, out.Service.NodeID)
		}
		return bumpNodes(ctx, tx, out.Change.Nodes)
	})
	return out, err
}

// TrimOutput keeps the end of a run's output.
func TrimOutput(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
	if len(s) <= MaxCronOutput {
		return s
	}
	s = s[len(s)-MaxCronOutput:]
	if i := strings.IndexByte(s, '\n'); i >= 0 && i < 1024 {
		s = s[i+1:]
	}
	return "[earlier output cut]\n" + strings.ToValidUTF8(s, "")
}

// Stale runs: a run its server has not started this long after it could
// is missed; one that ran this long past its timeout failed.
const (
	CronStartDeadline = 10 * time.Minute
	CronReportGrace   = 10 * time.Minute
)

// FailStaleCronRuns implements Store: runs a server never started are
// missed, and runs it stopped reporting on failed. It returns them.
func (s *PostgresStore) FailStaleCronRuns(ctx context.Context, now time.Time) ([]CronAlert, Change, error) {
	var out []CronAlert
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`UPDATE cron_runs r SET finished_at = $1,
			   status = CASE WHEN r.status = 'queued' THEN 'missed' ELSE 'failed' END,
			   message = CASE WHEN r.status = 'queued' THEN 'its server did not start it; is the server online?'
			                  ELSE 'its server stopped reporting on it' END
			 WHERE (r.status = 'queued' AND r.not_before < $2 AND (r.held_at IS NULL OR r.released_at IS NOT NULL)
			        AND NOT EXISTS (SELECT 1 FROM cron_runs o
			          WHERE o.job_id = r.job_id AND o.number < r.number AND o.status IN ('queued', 'running')))
			    OR (r.status = 'running' AND r.started_at + make_interval(secs => r.timeout_seconds) < $3)
			 RETURNING `+cronRunCols, now, now.Add(-CronStartDeadline), now.Add(-CronReportGrace))
		if err != nil {
			return err
		}
		runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CronRun, error) { return scanCronRun(row) })
		if err != nil {
			return err
		}
		for _, r := range runs {
			j, err := scanCronJob(tx.QueryRow(ctx, "SELECT "+cronJobCols+" FROM cron_jobs j WHERE j.id = $1", r.JobID))
			if err != nil {
				return err
			}
			svc, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", j.ServiceID))
			if err != nil {
				return err
			}
			out = append(out, CronAlert{Service: svc, Job: j, Run: r})
			change.Nodes = appendNode(change.Nodes, r.NodeID)
			change.Nodes = appendNode(change.Nodes, svc.NodeID)
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return out, change, err
}

// PruneCronRuns implements Store: finished runs older than before go, but
// each job keeps its newest.
func (s *PostgresStore) PruneCronRuns(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM cron_runs r WHERE r.created_at < $1 AND r.status NOT IN ('queued', 'running')
		   AND r.number < (SELECT max(o.number) FROM cron_runs o WHERE o.job_id = r.job_id)`, before)
	return tag.RowsAffected(), err
}

// CronAlerts implements Store: each job's newest finished run that failed,
// timed out, was skipped or was missed, unless a retry of it is waiting.
//
// A run skipped behind one that waits for a pre-deploy command is late, not
// missed: it says nothing itself, and it ends what an older run said. The run
// it waited behind has a lower number and ends after it, and still alerts.
func (s *PostgresStore) CronAlerts(ctx context.Context) ([]CronAlert, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT * FROM (
		   SELECT DISTINCT ON (r.job_id) `+cronRunCols+` FROM cron_runs r
		   WHERE r.status IN ('succeeded', 'failed', 'timed_out', 'skipped', 'missed')
		     AND NOT (r.status = 'skipped' AND r.held_deploy IS NOT NULL)
		   ORDER BY r.job_id, r.number DESC
		 ) newest
		 WHERE NOT EXISTS (SELECT 1 FROM cron_runs w WHERE w.job_id = newest.job_id AND w.number > newest.number
		         AND w.status = 'skipped' AND w.held_deploy IS NOT NULL AND w.created_at > newest.finished_at)`)
	if err != nil {
		return nil, err
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CronRun, error) { return scanCronRun(row) })
	if err != nil {
		return nil, err
	}
	var out []CronAlert
	for _, r := range runs {
		if r.Status == CronSucceeded {
			continue
		}
		var retrying bool
		if err := s.pool.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM cron_runs WHERE job_id = $1 AND number > $2 AND trigger = 'retry' AND status IN ('queued', 'running'))",
			r.JobID, r.Number).Scan(&retrying); err != nil {
			return nil, err
		}
		if retrying {
			continue
		}
		j, err := scanCronJob(s.pool.QueryRow(ctx, "SELECT "+cronJobCols+" FROM cron_jobs j WHERE j.id = $1", r.JobID))
		if err != nil {
			return nil, err
		}
		svc, err := s.scanService(s.pool.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", j.ServiceID))
		if err != nil {
			return nil, err
		}
		out = append(out, CronAlert{Service: svc, Job: j, Run: r})
	}
	return out, nil
}
