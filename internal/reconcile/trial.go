package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/workload"
)

// trial is a rollout whose new container has not passed its health check. It
// is written down before anything changes, because the agent can stop at any
// point of a rollout: without it, the next one would take a container that
// nobody checked for the one that serves, and delete the old version. A
// container without a trial has passed. See
// docs/adr/0126-servers-that-restart-run-long-or-run-busy.md.
type trial struct {
	// Container is the name of the new container, or empty once it is gone.
	Container string `json:"container,omitempty"`
	// Stopped are the IDs of the containers stopped to make room for it,
	// which start again if it fails.
	Stopped []string `json:"stopped,omitempty"`
	// Failed is set when it did not pass, but could not be removed yet.
	Failed bool `json:"failed,omitempty"`
}

// loadTrials reads the trials the last agent left, once.
func (w *Workloads) loadTrials() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.trialsRead || w.TrialsFile == "" {
		return
	}
	w.trialsRead = true
	raw, err := os.ReadFile(w.TrialsFile)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(raw, &w.trials)
	}
	if err != nil {
		w.Log.Warn("read which deploys were unfinished", "err", err)
	}
}

// saveTrialsLocked writes the trials down. w.mu is held.
func (w *Workloads) saveTrialsLocked() {
	if w.TrialsFile == "" {
		return
	}
	raw, err := json.Marshal(w.trials)
	if err == nil {
		err = fileutil.WriteAtomic(w.TrialsFile, raw, 0o600)
	}
	// Tried again on the next pass: an old trial would have a container that
	// passed checked again after a restart.
	w.trialsUnsaved = err != nil
	if err != nil {
		w.Log.Warn("write down which deploys are unfinished", "err", err)
	}
}

// keepTrials saves the trials again if the last time failed.
func (w *Workloads) keepTrials() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.trialsUnsaved {
		w.saveTrialsLocked()
	}
}

func (w *Workloads) trial(name string) (trial, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, ok := w.trials[name]
	return t, ok
}

func (w *Workloads) setTrial(name string, t trial) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.trials == nil {
		w.trials = map[string]trial{}
	}
	w.trials[name] = t
	w.saveTrialsLocked()
}

func (w *Workloads) endTrial(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.trials[name]; !ok {
		return
	}
	delete(w.trials, name)
	w.saveTrialsLocked()
}

// tidyTrials forgets the trials of workloads that are gone.
func (w *Workloads) tidyTrials(wanted map[string]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	before := len(w.trials)
	for name := range w.trials {
		if !wanted[name] {
			delete(w.trials, name)
		}
	}
	if len(w.trials) != before {
		w.saveTrialsLocked()
	}
}

// split takes the container on trial, if there is one, out of a workload's.
func (t trial) split(containers []docker.Container) (*docker.Container, []docker.Container) {
	i := slices.IndexFunc(containers, func(c docker.Container) bool { return t.Container != "" && c.Name() == t.Container })
	if i < 0 {
		return nil, containers
	}
	c := containers[i]
	return &c, slices.Delete(slices.Clone(containers), i, i+1)
}

// proven are a workload's containers without one on trial.
func (w *Workloads) proven(name string, containers []docker.Container) []docker.Container {
	t, _ := w.trial(name)
	_, rest := t.split(containers)
	return rest
}

// unfinished looks at a rollout that the agent did not see to its end. It
// returns the container whose check is still to be finished, if that is still
// wanted, and the workload's other containers. Otherwise it undoes the rollout.
func (w *Workloads) unfinished(ctx context.Context, spec workload.Spec, hash, net string, containers []docker.Container) (*docker.Container, []docker.Container, error) {
	t, ok := w.trial(spec.Name)
	if !ok {
		return nil, containers, nil
	}
	c, rest := t.split(containers)
	// One that never started may lack its config files.
	if c != nil && !t.Failed && c.State != "created" && spec.Site == nil && spec.Once == nil &&
		c.Labels[LabelSpecHash] == hash && (net == "" || c.Labels[LabelNet] == net) {
		return c, rest, nil
	}
	rest, err := w.undo(ctx, spec.Name, containers)
	return nil, rest, err
}

// undo takes back a rollout that did not finish: it removes the new container
// and starts those that were stopped for it. It returns the containers left.
// What it could not do is tried again on the next pass.
func (w *Workloads) undo(ctx context.Context, name string, containers []docker.Container) ([]docker.Container, error) {
	t, _ := w.trial(name)
	c, rest := t.split(containers)
	if c != nil {
		if err := w.removeAll(ctx, []docker.Container{*c}); err != nil {
			t.Failed = true
			w.setTrial(name, t)
			return rest, fmt.Errorf("an unfinished deploy is in the way: %w", err)
		}
		w.Log.Info("unfinished deploy undone", "workload", name, "container", short(c.ID))
	}
	rest = slices.Clone(rest)
	w.startAgain(ctx, name, t.Stopped, rest)
	return rest, nil
}

// startAgain starts the containers that a rollout stopped, after the new one
// failed and is gone, and ends the trial. Those that do not start are tried
// again on the next pass.
func (w *Workloads) startAgain(ctx context.Context, name string, stopped []string, containers []docker.Container) {
	var left []string
	for _, id := range stopped {
		i := slices.IndexFunc(containers, func(c docker.Container) bool { return c.ID == id })
		if i < 0 || containers[i].Running() {
			continue
		}
		if err := w.Runtime.StartContainer(ctx, id); err != nil {
			w.Log.Warn("restart previous container", "workload", name, "container", short(id), "err", err)
			left = append(left, id)
			continue
		}
		containers[i].State = "running"
		w.Log.Info("previous container restarted", "workload", name, "container", short(id))
	}
	if len(left) > 0 {
		w.setTrial(name, trial{Stopped: left})
		return
	}
	w.endTrial(name)
}
