package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AI plans and policies: see docs/adr/0039-ai-actions.md.

// PlanStatus is where a plan stands.
type PlanStatus string

const (
	// PlanNoAction: the AI found nothing it could do.
	PlanNoAction PlanStatus = "no_action"
	// PlanWriting: the AI is writing a fix of the code.
	PlanWriting PlanStatus = "writing"
	// PlanProposed waits for a person to approve or deny it.
	PlanProposed PlanStatus = "proposed"
	// PlanBlocked has a step a policy forbids, so it cannot run.
	PlanBlocked   PlanStatus = "blocked"
	PlanRunning   PlanStatus = "running"
	PlanSucceeded PlanStatus = "succeeded"
	PlanFailed    PlanStatus = "failed"
	PlanDenied    PlanStatus = "denied"
	// PlanExpired was not decided in time, or a newer plan replaced it.
	PlanExpired PlanStatus = "expired"
	PlanUndoing PlanStatus = "undoing"
	PlanUndone  PlanStatus = "undone"
)

// Policy modes: what a policy lets the AI do.
const (
	PolicyAuto    = "auto"    // run without approval
	PolicyApprove = "approve" // run once a person approves
	PolicyOff     = "off"     // never run
)

// Step results.
const (
	StepDone    = "done"
	StepFailed  = "failed"
	StepSkipped = "skipped"
	StepUndone  = "undone"
)

// PlanAction is one tool call.
type PlanAction struct {
	Tool     string `json:"tool"`
	Service  string `json:"service"`
	Deploy   int    `json:"deploy,omitempty"`
	Replicas int    `json:"replicas,omitempty"`
	Key      string `json:"key,omitempty"`
	Value    string `json:"value,omitempty"`
	// Pull and Head are the pull request to close, and its branch.
	Pull int    `json:"pull,omitempty"`
	Head string `json:"head,omitempty"`
}

// PlanStep is one step of a plan: its tool call, why, what the policies
// decided for it, and once run, how it went and how to undo it.
type PlanStep struct {
	PlanAction
	Why         string `json:"why,omitempty"`
	Description string `json:"description"`
	// Decision is the policy mode that applied: auto, approve or off.
	Decision string `json:"decision"`
	// Policy is the policy that decided, or 0 for DokForge's default.
	Policy int64  `json:"policy,omitempty"`
	Reason string `json:"reason,omitempty"`

	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	// DeployNumber is the deploy the step made.
	DeployNumber int `json:"deploy_number,omitempty"`
	// Undo is the call that undoes the step; nil if there is nothing to
	// undo, as after a restart.
	Undo *PlanAction `json:"undo,omitempty"`
	// Change is what the step changes in the code, and URL the pull request
	// it opened.
	Change *CodeChange `json:"change,omitempty"`
	URL    string      `json:"url,omitempty"`
}

// Plan is a set of actions the AI proposed after a diagnosis.
type Plan struct {
	ID              int64      `json:"id"`
	Project         string     `json:"project"`
	Environment     string     `json:"environment"`
	Service         string     `json:"service"`
	DiagnosisNumber int        `json:"diagnosis_number"`
	AlertID         int64      `json:"alert_id,omitempty"`
	Summary         string     `json:"summary"`
	Steps           []PlanStep `json:"steps"`
	Status          PlanStatus `json:"status"`
	RequestedBy     string     `json:"requested_by,omitempty"`
	// RequestedToken is the API token an agent proposed the plan with; that
	// token cannot approve it.
	RequestedToken string     `json:"-"`
	DecidedBy      string     `json:"decided_by,omitempty"`
	DecidedAt      *time.Time `json:"decided_at,omitempty"`
	// Auto says a policy approved it, not a person.
	Auto         bool       `json:"auto"`
	UndoneBy     string     `json:"undone_by,omitempty"`
	Verification string     `json:"verification,omitempty"`
	Message      string     `json:"message,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	// Code says it is a fix of the app's code, and CodeFix that the AI found
	// the cause there, so one can be asked for.
	Code    bool `json:"code,omitempty"`
	CodeFix bool `json:"code_fix,omitempty"`
	// Doing is what the AI is at while it writes one.
	Doing string `json:"doing,omitempty"`
}

// PlanFilter picks plans. Zero fields match all.
type PlanFilter struct {
	Project, Environment, Service string
	// Projects are those a member limited to some can reach, unless it is nil:
	// see User.OnlyProjects.
	Projects  []string
	Diagnosis int
	AlertID   int64
	Statuses  []PlanStatus
	Limit     int
}

const planColumns = `p.id, pr.name, e.name, p.service, p.diagnosis_number, coalesce(p.alert_id, 0), p.summary, p.steps, p.status,
	p.requested_by, p.requested_token, p.decided_by, p.decided_at, p.auto, p.undone_by, p.verification, p.message, p.created_at, p.finished_at, p.code, p.code_fix`

const planFrom = ` FROM ai_plans p JOIN environments e ON e.id = p.environment_id JOIN projects pr ON pr.id = e.project_id`

func scanPlan(row pgx.Row) (Plan, error) {
	var p Plan
	var steps []byte
	err := row.Scan(&p.ID, &p.Project, &p.Environment, &p.Service, &p.DiagnosisNumber, &p.AlertID, &p.Summary, &steps, &p.Status,
		&p.RequestedBy, &p.RequestedToken, &p.DecidedBy, &p.DecidedAt, &p.Auto, &p.UndoneBy, &p.Verification, &p.Message, &p.CreatedAt, &p.FinishedAt, &p.Code, &p.CodeFix)
	if err != nil {
		return p, err
	}
	p.Steps = []PlanStep{}
	return p, json.Unmarshal(steps, &p.Steps)
}

// CreatePlan implements Store. A plan after a diagnosis replaces the
// service's earlier diagnosis plans of its kind still waiting, which expire; an
// agent's plans stand side by side.
func (s *PostgresStore) CreatePlan(ctx context.Context, p Plan, now time.Time) (Plan, error) {
	steps, err := json.Marshal(p.Steps)
	if err != nil {
		return p, err
	}
	var id int64
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		envID, err := environmentIDOf(ctx, tx, p.Project, p.Environment)
		if err != nil {
			return err
		}
		if p.DiagnosisNumber > 0 {
			if _, err := tx.Exec(ctx,
				`UPDATE ai_plans SET status = 'expired', message = 'A newer plan replaced it.', finished_at = $3
				 WHERE environment_id = $1 AND service = $2 AND diagnosis_number > 0 AND code = $4 AND status IN ('proposed', 'blocked')`, envID, p.Service, now, p.Code); err != nil {
				return err
			}
		}
		var alert any
		if p.AlertID > 0 {
			alert = p.AlertID
		}
		return tx.QueryRow(ctx,
			`INSERT INTO ai_plans (environment_id, service, diagnosis_number, alert_id, summary, steps, status, requested_by, requested_token, message, created_at, code, code_fix)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id`,
			envID, p.Service, p.DiagnosisNumber, alert, clip(p.Summary, 1000), steps, p.Status, p.RequestedBy, p.RequestedToken, clip(p.Message, 2000), now, p.Code, p.CodeFix).Scan(&id)
	})
	if err != nil {
		return p, err
	}
	return s.GetPlan(ctx, id)
}

// GetPlan implements Store.
func (s *PostgresStore) GetPlan(ctx context.Context, id int64) (Plan, error) {
	p, err := scanPlan(s.pool.QueryRow(ctx, "SELECT "+planColumns+planFrom+" WHERE p.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, kindError(ErrNotFound, fmt.Errorf("no plan #%d", id))
	}
	return p, err
}

// ListPlans implements Store, newest first.
func (s *PostgresStore) ListPlans(ctx context.Context, f PlanFilter) ([]Plan, error) {
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.Project != "" {
		add("pr.name = $%d", f.Project)
		add("e.name = $%d", environmentName(f.Environment))
	}
	if f.Projects != nil {
		add("pr.name = ANY($%d)", f.Projects)
	}
	if f.Service != "" {
		add("p.service = $%d", f.Service)
	}
	if f.Diagnosis > 0 {
		add("p.diagnosis_number = $%d", f.Diagnosis)
	}
	if f.AlertID > 0 {
		add("p.alert_id = $%d", f.AlertID)
	}
	if len(f.Statuses) > 0 {
		st := make([]string, len(f.Statuses))
		for i, x := range f.Statuses {
			st[i] = string(x)
		}
		add("p.status = ANY($%d)", st)
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 200
	}
	q := "SELECT " + planColumns + planFrom
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, f.Limit)
	q += fmt.Sprintf(" ORDER BY p.id DESC LIMIT $%d", len(args))
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Plan, error) { return scanPlan(row) })
}

// MovePlan implements Store: it moves a plan from one of the statuses
// in from to status, recording who decided when decidedBy is set. It
// fails with ErrConflict if the plan has moved on.
func (s *PostgresStore) MovePlan(ctx context.Context, id int64, from []PlanStatus, status PlanStatus, decidedBy string, auto bool, now time.Time) (Plan, error) {
	st := make([]string, len(from))
	for i, x := range from {
		st[i] = string(x)
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE ai_plans SET status = $3,
		   decided_by = CASE WHEN $4 <> '' AND $3 IN ('running', 'denied') THEN $4 ELSE decided_by END,
		   decided_at = CASE WHEN $4 <> '' AND $3 IN ('running', 'denied') THEN $5 ELSE decided_at END,
		   auto = CASE WHEN $3 = 'running' AND status <> 'undoing' THEN $6 ELSE auto END,
		   undone_by = CASE WHEN $3 = 'undoing' THEN $4 ELSE undone_by END,
		   started_at = CASE WHEN $3 IN ('running', 'undoing') THEN $5 ELSE started_at END,
		   finished_at = CASE WHEN $3 IN ('denied', 'expired') THEN $5 ELSE finished_at END
		 WHERE id = $1 AND status = ANY($2)`, id, st, status, decidedBy, now, auto)
	if err != nil {
		return Plan{}, err
	}
	p, err := s.GetPlan(ctx, id)
	if err != nil {
		return p, err
	}
	if tag.RowsAffected() == 0 {
		return p, kindError(ErrConflict, fmt.Errorf("plan #%d is %s", id, strings.ReplaceAll(string(p.Status), "_", " ")))
	}
	return p, nil
}

// FinishPlan implements Store: it records how the plan's steps went.
func (s *PostgresStore) FinishPlan(ctx context.Context, id int64, status PlanStatus, steps []PlanStep, verification, message string, now time.Time) error {
	b, err := json.Marshal(steps)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`UPDATE ai_plans SET status = $2, steps = $3, verification = $4, message = $5, finished_at = $6 WHERE id = $1`,
		id, status, b, clip(verification, 8000), clip(message, 2000), now)
	return err
}

// ExpirePlans implements Store: plans still waiting since before expire,
// and plans left running when dokd stopped fail.
func (s *PostgresStore) ExpirePlans(ctx context.Context, before, stale, now time.Time) error {
	if _, err := s.pool.Exec(ctx,
		`UPDATE ai_plans SET status = 'expired', message = 'No one approved it in time.', finished_at = $2
		 WHERE status IN ('proposed', 'blocked') AND created_at < $1`, before, now); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx,
		`UPDATE ai_plans SET status = 'failed', message = 'DokForge restarted while the AI was writing. Ask again.', finished_at = $2
		 WHERE status = 'writing' AND created_at < $1`, stale, now); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM ai_plan_files f USING ai_plans p WHERE p.id = f.plan_id AND p.status NOT IN ('proposed', 'running')`); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE ai_plans SET status = 'failed', message = 'dokd stopped while it ran; check the service.', finished_at = $2
		 WHERE status IN ('running', 'undoing') AND coalesce(started_at, decided_at, created_at) < $1`, stale, now)
	return err
}

// CountAutoPlans implements Store: how many plans a policy approved in an
// environment since a time.
func (s *PostgresStore) CountAutoPlans(ctx context.Context, project, env string, since time.Time) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT count(*)"+planFrom+" WHERE pr.name = $1 AND e.name = $2 AND p.auto AND p.decided_at >= $3",
		project, environmentName(env), since).Scan(&n)
	return n, err
}

// LinkDiagnosisAlert implements Store.
func (s *PostgresStore) LinkDiagnosisAlert(ctx context.Context, project, env, name string, number int, alertID int64) error {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, "UPDATE diagnoses SET alert_id = $3 WHERE service_id = $1 AND number = $2", id, number, alertID)
	return err
}

func environmentIDOf(ctx context.Context, q querier, project, env string) (string, error) {
	var id string
	err := q.QueryRow(ctx, "SELECT e.id FROM environments e JOIN projects p ON p.id = e.project_id WHERE p.name = $1 AND e.name = $2",
		project, environmentName(env)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", kindError(ErrNotFound, fmt.Errorf("environment %s of project %s does not exist", environmentName(env), project))
	}
	return id, err
}

// AIPolicy says what the AI may do without approval: in a project and
// environment ("" is any), with some tools (none is all), at some times.
type AIPolicy struct {
	ID          int64    `json:"id"`
	Project     string   `json:"project,omitempty"`
	Environment string   `json:"environment,omitempty"`
	Tools       []string `json:"tools,omitempty"`
	Mode        string   `json:"mode"`
	// Days are the days of the week it applies on, 0 for Sunday; none is
	// every day.
	Days []int `json:"days,omitempty"`
	// Start and End are times of day, HH:MM; empty is all day. End before
	// Start runs past midnight.
	Start     string    `json:"start,omitempty"`
	End       string    `json:"end,omitempty"`
	TimeZone  string    `json:"time_zone"`
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

var clockRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Normalized checks a policy. knownTools are the tools there are.
func (p AIPolicy) Normalized(knownTools []string) (AIPolicy, error) {
	p.Project, p.Environment = strings.TrimSpace(p.Project), strings.TrimSpace(p.Environment)
	if p.Environment != "" && p.Project == "" && !environmentNameRe.MatchString(p.Environment) {
		return p, fmt.Errorf("%q is not an environment name", p.Environment)
	}
	switch p.Mode {
	case PolicyAuto, PolicyApprove, PolicyOff:
	default:
		return p, errors.New("a policy's mode is auto (run without approval), approve or off")
	}
	slices.Sort(p.Tools)
	p.Tools = slices.Compact(p.Tools)
	for _, t := range p.Tools {
		if !slices.Contains(knownTools, t) {
			return p, fmt.Errorf("there is no tool %q; the tools are %s", t, strings.Join(knownTools, ", "))
		}
	}
	slices.Sort(p.Days)
	p.Days = slices.Compact(p.Days)
	for _, d := range p.Days {
		if d < 0 || d > 6 {
			return p, errors.New("days are 0 (Sunday) to 6 (Saturday)")
		}
	}
	if (p.Start == "") != (p.End == "") || (p.Start != "" && (!clockRe.MatchString(p.Start) || !clockRe.MatchString(p.End))) {
		return p, errors.New("give both a start and an end time, as HH:MM, or neither")
	}
	if p.Start != "" && p.Start == p.End {
		return p, errors.New("the start and end times are the same")
	}
	if p.TimeZone == "" {
		p.TimeZone = "UTC"
	}
	if _, err := time.LoadLocation(p.TimeZone); err != nil {
		return p, fmt.Errorf("%q is not a time zone, such as Europe/Berlin", p.TimeZone)
	}
	return p, nil
}

// AIPolicies implements Store.
func (s *PostgresStore) AIPolicies(ctx context.Context) ([]AIPolicy, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, project, environment, tools, mode, days, start_time, end_time, time_zone, created_by, created_at
		 FROM ai_policies ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AIPolicy, error) {
		var p AIPolicy
		var days []int32
		err := row.Scan(&p.ID, &p.Project, &p.Environment, &p.Tools, &p.Mode, &days, &p.Start, &p.End, &p.TimeZone, &p.CreatedBy, &p.CreatedAt)
		for _, d := range days {
			p.Days = append(p.Days, int(d))
		}
		return p, err
	})
}

// AddAIPolicy implements Store. The policy must be Normalized; its project
// must exist.
func (s *PostgresStore) AddAIPolicy(ctx context.Context, p AIPolicy, now time.Time) (AIPolicy, error) {
	if p.Project != "" {
		if _, err := projectIDOf(ctx, s.pool, p.Project); err != nil {
			return p, err
		}
		if p.Environment != "" {
			if _, err := environmentIDOf(ctx, s.pool, p.Project, p.Environment); err != nil {
				return p, err
			}
		}
	}
	if p.Tools == nil {
		p.Tools = []string{}
	}
	days := make([]int32, len(p.Days))
	for i, d := range p.Days {
		days[i] = int32(d)
	}
	p.CreatedAt = now
	err := s.pool.QueryRow(ctx,
		`INSERT INTO ai_policies (project, environment, tools, mode, days, start_time, end_time, time_zone, created_by, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		p.Project, p.Environment, p.Tools, p.Mode, days, p.Start, p.End, p.TimeZone, p.CreatedBy, now).Scan(&p.ID)
	return p, err
}

// DeleteAIPolicy implements Store.
func (s *PostgresStore) DeleteAIPolicy(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM ai_policies WHERE id = $1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no policy #%d", id))
	}
	return err
}
