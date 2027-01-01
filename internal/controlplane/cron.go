package controlplane

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/cron"
	"github.com/Disdemon/DokForge/internal/state"
)

// Cron jobs: see docs/adr/0033-cron-jobs.md.

// EventCron is published when a cron job or one of its runs changes.
const EventCron = "cron"

const (
	// CronInterval is how often the scheduler looks for jobs that are due.
	CronInterval = 15 * time.Second
	// CronLate is how late a scheduled time may be handled and still run;
	// later than that, dokd was not running, and the run is missed.
	CronLate = 2 * time.Minute
	// CronRetention is how long runs are kept.
	CronRetention = 30 * 24 * time.Hour
	// cronPreviewRuns is how many next times a job shows.
	cronPreviewRuns = 5
)

// CronJobView is a cron job with its next scheduled times.
type CronJobView struct {
	state.CronJob
	NextRuns []time.Time `json:"next_runs"`
}

func cronView(j state.CronJob, now time.Time) CronJobView {
	v := CronJobView{CronJob: j, NextRuns: []time.Time{}}
	if !j.Enabled {
		return v
	}
	if s, err := cron.Parse(j.Schedule, j.Timezone); err == nil {
		v.NextRuns = s.NextN(now, cronPreviewRuns)
	}
	return v
}

// CronJobRequest makes a cron job; zero values take the defaults.
type CronJobRequest struct {
	Name           string `json:"name"`
	Schedule       string `json:"schedule"`
	Timezone       string `json:"timezone,omitempty"`
	Command        string `json:"command"`
	Overlap        string `json:"overlap,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	Retries        int    `json:"retries,omitempty"`
	// Enabled is true when left out.
	Enabled *bool `json:"enabled,omitempty"`
}

// CronJobPatch changes the fields of a cron job it sets.
type CronJobPatch struct {
	Schedule       *string `json:"schedule,omitempty"`
	Timezone       *string `json:"timezone,omitempty"`
	Command        *string `json:"command,omitempty"`
	Overlap        *string `json:"overlap,omitempty"`
	TimeoutSeconds *int    `json:"timeout_seconds,omitempty"`
	Retries        *int    `json:"retries,omitempty"`
	Enabled        *bool   `json:"enabled,omitempty"`
}

// ListCronJobs returns a service's cron jobs.
func (cp *ControlPlane) ListCronJobs(ctx context.Context, project, env, service string) ([]CronJobView, error) {
	jobs, err := cp.store.ListCronJobs(ctx, project, env, service)
	if err != nil {
		return nil, storeErr(err)
	}
	now := cp.now()
	out := make([]CronJobView, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, cronView(j, now))
	}
	return out, nil
}

// CreateCronJob adds a cron job to a service.
func (cp *ControlPlane) CreateCronJob(ctx context.Context, project, env, service string, req CronJobRequest) (CronJobView, error) {
	j := state.CronJob{Name: req.Name, Schedule: req.Schedule, Timezone: req.Timezone, Command: req.Command,
		Overlap: req.Overlap, TimeoutSeconds: req.TimeoutSeconds, Retries: req.Retries, Enabled: req.Enabled == nil || *req.Enabled}
	now := cp.now()
	j, err := cp.store.CreateCronJob(ctx, project, env, service, j, now)
	if err != nil {
		return CronJobView{}, storeErr(err)
	}
	cp.emit(EventCron, project, env, service)
	return cronView(j, now), nil
}

// UpdateCronJob changes a cron job.
func (cp *ControlPlane) UpdateCronJob(ctx context.Context, project, env, service, name string, p CronJobPatch) (CronJobView, error) {
	now := cp.now()
	j, err := cp.store.UpdateCronJob(ctx, project, env, service, name, func(j state.CronJob) state.CronJob {
		set(&j.Schedule, p.Schedule)
		set(&j.Timezone, p.Timezone)
		set(&j.Command, p.Command)
		set(&j.Overlap, p.Overlap)
		set(&j.TimeoutSeconds, p.TimeoutSeconds)
		set(&j.Retries, p.Retries)
		set(&j.Enabled, p.Enabled)
		return j
	}, now)
	if err != nil {
		return CronJobView{}, storeErr(err)
	}
	cp.emit(EventCron, project, env, service)
	return cronView(j, now), nil
}

func set[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

// DeleteCronJob removes a cron job; a run that is going is stopped.
func (cp *ControlPlane) DeleteCronJob(ctx context.Context, project, env, service, name string) error {
	change, err := cp.store.DeleteCronJob(ctx, project, env, service, name)
	if err != nil {
		return storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventCron, project, env, service)
	return nil
}

// RunCronJob runs a cron job now.
func (cp *ControlPlane) RunCronJob(ctx context.Context, project, env, service, name string) (state.CronRun, error) {
	run, change, err := cp.store.RunCronJob(ctx, project, env, service, name, cp.now())
	if err != nil {
		return run, storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventCron, project, env, service)
	return run, nil
}

// ListCronRuns returns a cron job's newest runs.
func (cp *ControlPlane) ListCronRuns(ctx context.Context, project, env, service, name string) ([]state.CronRun, error) {
	runs, err := cp.store.ListCronRuns(ctx, project, env, service, name)
	return runs, storeErr(err)
}

// GetCronRun returns a run with its output.
func (cp *ControlPlane) GetCronRun(ctx context.Context, project, env, service, name string, number int) (state.CronRun, error) {
	run, err := cp.store.GetCronRun(ctx, project, env, service, name, number)
	return run, storeErr(err)
}

// CronPreview returns the next times a schedule fires, or why it is not
// one.
func (cp *ControlPlane) CronPreview(schedule, timezone string) ([]time.Time, error) {
	s, err := cron.Parse(schedule, timezone)
	if err != nil {
		return nil, &invalidArgError{err}
	}
	return s.NextN(cp.now(), cronPreviewRuns), nil
}

// planCron decides what a job that is due does now: run for the newest
// scheduled time that is not too late, and count the older ones as missed.
func planCron(j state.CronJob, now time.Time) (state.CronPlan, error) {
	plan := state.CronPlan{Due: *j.NextAt}
	s, err := cron.Parse(j.Schedule, j.Timezone)
	if err != nil {
		return plan, err
	}
	var times []time.Time
	for t := *j.NextAt; !t.IsZero() && !t.After(now) && len(times) < 100_000; t = s.Next(t) {
		times = append(times, t)
	}
	if n := len(times); n > 0 && now.Sub(times[n-1]) <= CronLate {
		plan.RunAt = &times[n-1]
		times = times[:n-1]
	}
	if len(times) > 0 {
		plan.Missed, plan.MissedFrom, plan.MissedTo = len(times), times[0], times[len(times)-1]
	}
	if next := s.Next(now); !next.IsZero() {
		plan.Next = &next
	}
	return plan, nil
}

// scheduleCron starts the runs of the jobs that are due.
func (cp *ControlPlane) scheduleCron(ctx context.Context) error {
	now := cp.now()
	jobs, err := cp.store.DueCronJobs(ctx, now)
	if err != nil {
		return err
	}
	var errs []error
	for _, j := range jobs {
		plan, err := planCron(j, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("cron job %s: %w", j.ID, err))
			continue
		}
		out, err := cp.store.ScheduleCronJob(ctx, j.ID, plan, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("cron job %s: %w", j.ID, err))
			continue
		}
		if len(out.Runs) == 0 {
			continue
		}
		cp.notify(out.Change)
		svc := out.Service
		for _, r := range out.Runs {
			switch r.Status {
			case state.CronQueued:
				cp.log.Info("cron run queued", "service", svc.Label(), "job", j.Name, "number", r.Number)
			default:
				cp.log.Warn("cron run "+string(r.Status), "service", svc.Label(), "job", j.Name, "number", r.Number, "reason", r.Message)
			}
		}
		cp.emit(EventCron, svc.Project, svc.Environment, svc.Name)
	}
	if len(jobs) > 0 {
		// Skipped and missed runs alert at once.
		cp.checkAlertsSoon()
	}
	return errors.Join(errs...)
}

// sweepCron holds and lets go runs that wait for a pre-deploy command, ends
// runs their servers never started or stopped reporting on, and starts the
// runs that are due.
func (cp *ControlPlane) sweepCron(ctx context.Context) error {
	// First, so that a waiting run is never taken for one not started.
	held := cp.sweepCronHolds(ctx)
	stale, change, err := cp.store.FailStaleCronRuns(ctx, cp.now())
	if err != nil {
		return errors.Join(held, err)
	}
	cp.notify(change)
	for _, a := range stale {
		cp.log.Warn("cron run "+string(a.Run.Status), "service", a.Service.Label(), "job", a.Job.Name, "number", a.Run.Number, "reason", a.Run.Message)
		cp.emit(EventCron, a.Service.Project, a.Service.Environment, a.Service.Name)
	}
	return errors.Join(held, cp.scheduleCron(ctx))
}

func cronRunJobs(runs []state.CronRunJob) []*agentv1.CronRun {
	out := make([]*agentv1.CronRun, 0, len(runs))
	for _, r := range runs {
		out = append(out, &agentv1.CronRun{
			JobId:          r.JobID,
			Job:            r.Job,
			Number:         uint64(r.Number),
			Workload:       r.Workload,
			Command:        cron.Argv(r.Command),
			TimeoutSeconds: uint32(r.Timeout / time.Second),
			NotBefore:      timestamppb.New(r.NotBefore),
		})
	}
	return out
}

func cronRunKey(r *agentv1.CronRunStatus) string {
	return fmt.Sprintf("%s#%d", r.GetJobId(), r.GetNumber())
}

func cronRunState(s agentv1.CronRunState) (state.CronRunStatus, bool) {
	switch s {
	case agentv1.CronRunState_CRON_RUN_STATE_RUNNING:
		return state.CronRunning, true
	case agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED:
		return state.CronSucceeded, true
	case agentv1.CronRunState_CRON_RUN_STATE_FAILED:
		return state.CronFailed, true
	case agentv1.CronRunState_CRON_RUN_STATE_TIMED_OUT:
		return state.CronTimedOut, true
	}
	return "", false
}

// settleCronRuns records what a node reported about its cron runs, skipping
// statuses it already reported.
func (cp *ControlPlane) settleCronRuns(ctx context.Context, nodeID string, prev map[string]*agentv1.CronRunStatus, req *agentv1.ReportStatusRequest) error {
	var errs []error
	alert := false
	for _, r := range req.GetCronRuns() {
		if p, ok := prev[cronRunKey(r)]; ok && proto.Equal(p, r) {
			continue
		}
		st, ok := cronRunState(r.GetState())
		if !ok {
			continue
		}
		upd := state.CronRunUpdate{Status: st, Message: r.GetMessage(), Output: r.GetOutput()}
		if r.GetStartedAt() != nil {
			t := r.GetStartedAt().AsTime()
			if now := cp.now(); t.After(now) {
				t = now // the node's clock is ahead
			}
			upd.StartedAt = &t
		}
		// A run that could not start has a message and no exit code.
		if st == state.CronSucceeded || (st == state.CronFailed && r.GetExitCode() != 0) {
			code := int(r.GetExitCode())
			upd.ExitCode = &code
		}
		out, err := cp.store.UpdateCronRun(ctx, nodeID, r.GetJobId(), int(r.GetNumber()), upd, cp.now())
		if errors.Is(err, state.ErrNotFound) {
			continue // cancelled, or the job is gone
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("record cron run %s: %w", cronRunKey(r), err))
			continue
		}
		svc := out.Service
		cp.emit(EventCron, svc.Project, svc.Environment, svc.Name)
		if !out.Settled {
			continue
		}
		cp.notify(out.Change)
		run := out.Run
		switch run.Status {
		case state.CronSucceeded:
			cp.log.Info("cron run succeeded", "service", svc.Label(), "job", out.Job.Name, "number", run.Number)
		default:
			cp.log.Warn("cron run "+string(run.Status), "service", svc.Label(), "job", out.Job.Name, "number", run.Number,
				"exit_code", run.ExitCode, "reason", run.Message, "retry", out.Retry != nil)
		}
		alert = true
	}
	if alert {
		cp.checkAlertsSoon()
	}
	return errors.Join(errs...)
}

// checkAlertsSoon checks the alert rules now, rather than at the next tick,
// so a cron run that went wrong alerts at once.
func (cp *ControlPlane) checkAlertsSoon() {
	select {
	case cp.alertNow <- struct{}{}:
	default:
	}
}
