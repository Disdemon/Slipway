package controlplane

import (
	"context"
	"errors"
	"fmt"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// A queued cron run waits while its service's pre-deploy command is due: see
// docs/adr/0048-pre-deploy-command.md.

// cronHold is what a queued run does about its service's pre-deploy command.
type cronHold struct {
	// hold: it must not start yet.
	hold bool
	// serving: it starts on the image of the container that serves, since the
	// new version may not be run.
	serving bool
	// expired: it has just waited as long as it may.
	expired bool
}

// cronWait is how long a job's runs have waited for the command of the
// deploy that is pending: see state.Store.CronWait.
type cronWait struct {
	since   *time.Time
	expired bool
}

// decideCronHold works out a queued run's cronHold. A job's runs wait as long
// as the command itself may run, counted from when the first of them was held
// for the deploy, or from when this one was held for an earlier deploy.
func decideCronHold(svc state.Service, heldAt, releasedAt *time.Time, expired bool, wait cronWait, now time.Time) cronHold {
	switch {
	case svc.AwaitsPreDeploy():
		if expired {
			return cronHold{serving: true}
		}
		since := wait.since
		if heldAt != nil && releasedAt == nil && (since == nil || heldAt.Before(*since)) {
			since = heldAt
		}
		limit := time.Duration(svc.Spec.PreDeployTimeout()) * time.Second
		if wait.expired || (since != nil && now.Sub(*since) >= limit) {
			return cronHold{serving: true, expired: true}
		}
		return cronHold{hold: true}
	case svc.PreDeployDidNotSucceed():
		return cronHold{serving: true}
	}
	// The command failed and DokForge rolled back: a run that waited starts
	// on what kept serving, not on whatever the image's tag now names.
	return cronHold{serving: heldAt != nil && svc.Deploy.Automatic}
}

// syncCronHold decides what a queued run does and records on it that it
// waits, or no longer does. changed says the record changed. A run that is
// not due yet is held without being recorded as waiting.
func (cp *ControlPlane) syncCronHold(ctx context.Context, svc state.Service, jobID string, number int,
	notBefore time.Time, heldAt, releasedAt *time.Time, expired bool) (d cronHold, changed bool, err error) {
	now := cp.now()
	var wait cronWait
	if svc.AwaitsPreDeploy() && !expired {
		if wait.since, wait.expired, err = cp.store.CronWait(ctx, jobID, svc.Deploy.Number); err != nil {
			// Without knowing, it waits.
			return cronHold{hold: true}, false, err
		}
	}
	d = decideCronHold(svc, heldAt, releasedAt, expired, wait, now)
	// An agent that cannot start a run on the serving image goes on waiting
	// for the command, which its own timeout ends.
	if svc.AwaitsPreDeploy() && cp.hub.lacksCronHold(svc.NodeID) {
		d = cronHold{hold: true}
	}
	due := !notBefore.After(now)
	held := heldAt != nil && releasedAt == nil
	if due && (d.hold || (d.expired && !held)) {
		// The latter is recorded as let go at once, to say why it runs the
		// version it does.
		if changed, err = cp.store.HoldCronRun(ctx, jobID, number, svc.Deploy.Number, now); err != nil {
			return d, false, err
		}
		held = held || changed
	}
	if !d.hold && held {
		var change state.Change
		if change, changed, err = cp.store.ReleaseCronRun(ctx, jobID, number, d.expired, now); err != nil {
			return d, false, err
		}
		cp.notify(change)
	}
	return d, changed, nil
}

// cronState is the cron runs of a node's desired state, with those that wait
// for a pre-deploy command marked. It goes by the services the rest of that
// state was made from, so a run never gets a newer word than its image. An
// agent that does not hold runs back is not given one it would start on the
// wrong version: it stays queued.
func (cp *ControlPlane) cronState(ctx context.Context, services []state.Service, runs []state.CronRunJob) []*agentv1.CronRun {
	all := cronRunJobs(runs)
	out := make([]*agentv1.CronRun, 0, len(all))
	for i, r := range runs {
		run := all[i]
		if !r.Queued {
			out = append(out, run) // it has started
			continue
		}
		omit := false
		for _, svc := range services {
			if svc.ID != r.ServiceID || svc.Replica > 1 {
				continue
			}
			if svc.OfflineForMove() {
				omit = true // it starts once the service has moved
				break
			}
			d, _, err := cp.syncCronHold(ctx, svc, r.JobID, r.Number, r.NotBefore, r.HeldAt, r.ReleasedAt, r.HoldExpired)
			if err != nil {
				cp.log.Warn("record a waiting cron run", "service", svc.Label(), "job", r.Job, "number", r.Number, "err", err)
			}
			run.Hold, run.Serving = d.hold, d.serving
			// After an automatic rollback the workload's image is the one
			// that serves, so any agent may start the run.
			omit = (d.hold || (d.serving && !svc.Deploy.Automatic)) && cp.hub.lacksCronHold(svc.NodeID)
			break
		}
		if !omit {
			out = append(out, run)
		}
	}
	return out
}

// sweepCronHolds records the runs that have come to wait for a pre-deploy
// command, and lets go of those that have waited as long as they may, or
// whose wait is over, telling their servers.
func (cp *ControlPlane) sweepCronHolds(ctx context.Context) error {
	pending, err := cp.store.PendingCronRuns(ctx, cp.now())
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range pending {
		svc, r := p.Service, p.Run
		d, changed, err := cp.syncCronHold(ctx, svc, r.JobID, r.Number, r.NotBefore, r.HeldAt, r.ReleasedAt, r.HoldExpired)
		if err != nil {
			errs = append(errs, fmt.Errorf("cron run %s#%d: %w", r.JobID, r.Number, err))
			continue
		}
		if !changed {
			continue
		}
		cp.emit(EventCron, svc.Project, svc.Environment, svc.Name)
		if d.hold {
			cp.log.Info("cron run waits for a pre-deploy command", "service", svc.Label(), "job", p.Job.Name,
				"number", r.Number, "deploy", svc.Deploy.Number)
			continue
		}
		if d.expired {
			cp.log.Warn("cron run stops waiting for a pre-deploy command", "service", svc.Label(), "job", p.Job.Name,
				"number", r.Number, "deploy", svc.Deploy.Number)
		}
	}
	return errors.Join(errs...)
}
