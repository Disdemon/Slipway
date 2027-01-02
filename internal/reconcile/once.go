package reconcile

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Workloads that run once per deploy, such as one that fills a database: the
// agent starts one container for each deploy, never blocks on it, and leaves
// it stopped once it ends, for its logs. Its deploy is what it is known by, so
// an agent that restarts finds the run again, and dokd says when a deploy has
// ended, so none is run twice because its container went away. See
// docs/adr/0078-services-that-run-once.md.

// reconcileOnce starts the run of a workload's deploy, or says how it goes.
func (w *Workloads) reconcileOnce(ctx context.Context, spec workload.Spec, turn rolloutTurn, existing []docker.Container) (*agentv1.WorkloadStatus, error) {
	hash := spec.Hash()
	st := &agentv1.WorkloadStatus{Name: spec.Name, SpecHash: hash}
	w.Watch.unserve(spec.Name)
	w.Sleep.drop(spec.Name)

	deploy := strconv.FormatUint(turn.deploy, 10)
	var mine *docker.Container
	var old []docker.Container
	for i, c := range existing {
		if mine == nil && c.Labels[LabelDeploy] == deploy && c.Labels[LabelSpecHash] == hash {
			mine = &existing[i]
		} else {
			old = append(old, c)
		}
	}
	if mine != nil {
		w.setServing(spec.Name, mine.Name()) // the one whose logs people see
		st.ContainerId = mine.ID
		return st, errors.Join(w.followOnce(ctx, spec, turn, *mine, st), w.removeAll(ctx, old))
	}

	switch f, failed := w.failure(spec.Name); {
	case failed && f.hash == hash && f.deploy == turn.deploy:
		w.reportFailure(st, f)
		return st, nil
	case turn.done:
		// Its container was cleaned up, or it moved here since.
		st.State = agentv1.WorkloadState_WORKLOAD_STATE_FINISHED
		return st, nil
	case turn.waiting != "":
		st.State, st.Message = agentv1.WorkloadState_WORKLOAD_STATE_STARTING, turn.waiting
		return st, nil
	}

	id, err := w.startOnce(ctx, spec, hash, deploy, old)
	if err != nil {
		if ctx.Err() != nil {
			return st, err // the agent is stopping: it did not fail
		}
		f := failure{hash: hash, deploy: turn.deploy, message: err.Error()}
		w.mu.Lock()
		if w.failed == nil {
			w.failed = map[string]failure{}
		}
		w.failed[spec.Name] = f
		w.mu.Unlock()
		w.reportFailure(st, f)
		return st, errors.New(st.Message)
	}
	w.clearFailure(spec.Name)
	w.watch(ctx, id, time.Now().Add(spec.OnceTimeout()))
	st.ContainerId, st.State = id, agentv1.WorkloadState_WORKLOAD_STATE_STARTING
	return st, nil
}

// startOnce starts the run of a deploy. One of an earlier deploy that still
// runs is stopped first, as any service's old version is.
func (w *Workloads) startOnce(ctx context.Context, spec workload.Spec, hash, deploy string, old []docker.Container) (string, error) {
	if err := spec.MissingFile(); err != nil {
		return "", err
	}
	image := workload.NormalizeImage(spec.Image)
	if err := w.ensureImage(ctx, spec.Name, image); err != nil {
		return "", fmt.Errorf("pull %s: %w", image, err)
	}
	if err := w.claimVolumes(ctx, spec); err != nil {
		return "", err
	}
	if err := w.removeAll(ctx, old); err != nil {
		return "", err
	}
	cfg := w.containerConfig(spec, image, hash)
	var err error
	if cfg.Cmd, err = w.CommandFor(ctx, cfg, cfg.Cmd); err != nil {
		return "", err
	}
	cfg.Labels[LabelDeploy] = deploy
	cfg.HostConfig.RestartPolicy = docker.RestartPolicy{Name: "no"}
	if n := spec.Once.Retries; n > 0 {
		cfg.HostConfig.RestartPolicy = docker.RestartPolicy{Name: "on-failure", MaximumRetryCount: n}
	}
	name := "dokforge-" + spec.Name + "-run-" + deploy
	id, err := w.Runtime.CreateContainer(ctx, name, cfg)
	if err != nil {
		return "", err
	}
	if err := w.Runtime.StartContainer(ctx, id); err != nil {
		if rmErr := w.Runtime.RemoveContainer(ctx, id); rmErr != nil {
			w.Log.Warn("remove failed container", "workload", spec.Name, "container", short(id), "err", rmErr)
		}
		return "", fmt.Errorf("start: %w", err)
	}
	w.setServing(spec.Name, name)
	w.Log.Info("workload that runs once started", "workload", spec.Name, "deploy", deploy, "container", short(id))
	return id, nil
}

// followOnce fills in how the run of a deploy goes, and stops one that takes
// longer than it may.
func (w *Workloads) followOnce(ctx context.Context, spec workload.Spec, turn rolloutTurn, c docker.Container, st *agentv1.WorkloadStatus) error {
	st.State = agentv1.WorkloadState_WORKLOAD_STATE_STARTING
	d, err := w.Runtime.InspectContainer(ctx, c.ID)
	if err != nil {
		return fmt.Errorf("inspect: %w", err)
	}
	limit := spec.OnceTimeout()
	begun := time.Now()
	if c.Created > 0 {
		begun = time.Unix(c.Created, 0)
	}
	if d.State.Status == "created" && !turn.done {
		// The agent stopped between making the container and starting it, or
		// it did not start: it is made anew.
		if err := w.removeAll(ctx, []docker.Container{c}); err != nil {
			return err
		}
		if w.Wake != nil {
			w.Wake()
		}
		return nil
	}
	if d.State.Running || d.State.Restarting {
		if time.Since(begun) < limit {
			w.watch(ctx, c.ID, begun.Add(limit))
			return nil
		}
		if err := w.Runtime.StopContainer(ctx, c.ID, w.StopTimeout); err != nil {
			return fmt.Errorf("stop: %w", err)
		}
		w.Log.Warn("workload that runs once took too long; stopped", "workload", spec.Name, "container", short(c.ID), "limit", limit)
		if w.Wake != nil {
			w.Wake() // to report the end
		}
		return nil
	}

	why := ""
	switch {
	// One stopped at its limit may still exit 0.
	case dockerTime(d.State.FinishedAt, begun).Sub(begun) >= limit:
		why = fmt.Sprintf("it was stopped, as it had not finished after %s", limit)
	case d.State.OOMKilled:
		why = "it ran out of memory"
	case d.State.ExitCode == 137:
		why = "it was killed (exit code 137): it ran out of memory, or was stopped"
	case d.State.ExitCode != 0:
		why = fmt.Sprintf("it exited with code %d", d.State.ExitCode)
	}
	if why == "" {
		st.State, st.FinishedDeploy = agentv1.WorkloadState_WORKLOAD_STATE_FINISHED, turn.deploy
		return nil
	}
	if n := spec.Once.Retries; n > 0 && d.RestartCount > 0 {
		why += fmt.Sprintf(", and was tried %d times", d.RestartCount+1)
	}
	w.reportFailure(st, failure{hash: st.SpecHash, deploy: turn.deploy, message: why})
	st.State = agentv1.WorkloadState_WORKLOAD_STATE_FAILED
	return nil
}
