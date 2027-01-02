package reconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/cron"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Pre-deploy commands run in a container of their own, started by one pass
// and looked at by the next ones, so a long command holds up nothing else on
// the server. The container stays until dokd has heard how it ended, which
// is how an agent restart does not run it twice. See
// docs/adr/0048-pre-deploy-command.md.

// Labels on a pre-deploy command's container. It has no LabelWorkload or
// LabelManaged, so nothing takes it for the service's own.
const (
	LabelPreDeploy         = "dokforge.pre-deploy"
	LabelPreDeployWorkload = "dokforge.pre-deploy.workload"
	LabelPreDeployDeploy   = "dokforge.pre-deploy.deploy"
	LabelPreDeployTimeout  = "dokforge.pre-deploy.timeout"
)

// ImageInspector reads an image's entrypoint and variables. *docker.Client
// implements it.
type ImageInspector interface {
	ImageEntrypoint(ctx context.Context, ref string) ([]string, error)
	ImageEnv(ctx context.Context, ref string) ([]string, error)
}

// Waiter blocks until a container stops. *docker.Client implements it.
type Waiter interface {
	WaitContainer(ctx context.Context, id string) (int, error)
}

// preDeployRuns lists the pre-deploy containers on the node, by workload.
func (w *Workloads) preDeployRuns(ctx context.Context) (map[string][]docker.Container, error) {
	cs, err := w.Runtime.ListContainers(ctx, map[string]string{LabelNode: w.NodeID, LabelPreDeploy: "true"})
	if err != nil {
		return nil, fmt.Errorf("list pre-deploy containers: %w", err)
	}
	out := map[string][]docker.Container{}
	for _, c := range cs {
		name := c.Labels[LabelPreDeployWorkload]
		out[name] = append(out[name], c)
	}
	return out, nil
}

// preDeploy starts a deploy's pre-deploy command, or says how the one it
// started earlier goes. runs are the workload's pre-deploy containers.
func (w *Workloads) preDeploy(ctx context.Context, spec workload.Spec, deploy uint64, runs []docker.Container) *agentv1.PreDeployStatus {
	st := &agentv1.PreDeployStatus{Deploy: deploy, State: agentv1.PreDeployState_PRE_DEPLOY_STATE_RUNNING}
	fail := func(format string, args ...any) *agentv1.PreDeployStatus {
		st.State = agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED
		st.Message = fmt.Sprintf(format, args...)
		return st
	}
	want := strconv.FormatUint(deploy, 10)
	var mine *docker.Container
	for i := range runs {
		switch c := &runs[i]; {
		case c.Labels[LabelPreDeployDeploy] == want:
			mine = c
		case c.Running():
			// Two migrations at once are worse than a late one.
			st.Message = "waiting for the pre-deploy command of an earlier deploy"
			return st
		}
	}
	// Once a start has been reported as failed, dokd ends the deploy: a
	// later pass must not run the command after all.
	couldNotStart := func(err error) *agentv1.PreDeployStatus {
		if ctx.Err() != nil {
			st.Message = "could not start yet: " + err.Error()
			return st
		}
		msg := "could not start: " + err.Error()
		w.mu.Lock()
		if w.unstarted == nil {
			w.unstarted = map[string]startFailure{}
		}
		w.unstarted[spec.Name] = startFailure{deploy: deploy, message: msg}
		w.mu.Unlock()
		return fail("%s", msg)
	}
	w.mu.Lock()
	gaveUp, ok := w.unstarted[spec.Name]
	w.mu.Unlock()
	if ok && gaveUp.deploy == deploy {
		return fail("%s", gaveUp.message)
	}
	timeout := time.Duration(spec.PreDeployTimeout()) * time.Second
	if mine == nil {
		id, err := w.startPreDeploy(ctx, spec, deploy)
		if err != nil {
			return couldNotStart(err)
		}
		w.watch(ctx, id, time.Now().Add(timeout))
		return st
	}
	d, err := w.Runtime.InspectContainer(ctx, mine.ID)
	if err != nil {
		st.Message = "inspect the pre-deploy command: " + err.Error()
		return st
	}
	if d.State.Status == "created" {
		// The agent stopped between making the container and starting it.
		if err := w.Runtime.StartContainer(ctx, mine.ID); err != nil {
			return couldNotStart(err)
		}
		w.watch(ctx, mine.ID, time.Now().Add(timeout))
		return st
	}
	created := time.Now()
	if mine.Created > 0 {
		created = time.Unix(mine.Created, 0)
	}
	started := dockerTime(d.State.StartedAt, created)
	if d.State.Running {
		if time.Since(started) < timeout {
			w.watch(ctx, mine.ID, started.Add(timeout))
			return st
		}
		if err := w.Runtime.StopContainer(ctx, mine.ID, w.StopTimeout); err != nil {
			w.Log.Warn("stop the pre-deploy command", "workload", spec.Name, "err", err)
			return st
		}
		// Report the end on the next pass, with what it printed.
		if w.Wake != nil {
			w.Wake()
		}
		return st
	}
	st.State = agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED
	switch {
	// A command stopped at its timeout may still exit 0.
	case dockerTime(d.State.FinishedAt, started).Sub(started) >= timeout:
		fail("timed out after %s", timeout)
	case d.State.ExitCode == 137:
		fail("was killed (exit code 137): it ran out of memory, or was stopped")
	case d.State.ExitCode != 0:
		fail("exited with code %d", d.State.ExitCode)
	}
	if r, ok := w.Runtime.(LogReader); ok {
		out, err := r.Logs(ctx, mine.ID, docker.LogOptions{Tail: FailedLogLines})
		if err != nil {
			w.Log.Warn("read the pre-deploy command's output", "workload", spec.Name, "err", err)
		}
		st.Output = strings.ToValidUTF8(out, "�")
		if len(st.Output) > maxPreDeployOutput {
			st.Output = strings.ToValidUTF8(st.Output[len(st.Output)-maxPreDeployOutput:], "")
		}
	}
	return st
}

// startFailure is a deploy's command that could not be started.
type startFailure struct {
	deploy  uint64
	message string
}

// maxPreDeployOutput bounds what a status report carries of one command.
const maxPreDeployOutput = 64 << 10

// dockerTime reads a time as Docker writes it, or returns fallback.
func dockerTime(s string, fallback time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil && t.Year() > 1 {
		return t
	}
	return fallback
}

// startPreDeploy makes and starts the container of a deploy's pre-deploy
// command: the service's, as a cron run's is, running the command.
func (w *Workloads) startPreDeploy(ctx context.Context, spec workload.Spec, deploy uint64) (string, error) {
	if err := spec.MissingFile(); err != nil {
		return "", err
	}
	image := workload.NormalizeImage(spec.Image)
	if err := w.ensureImage(ctx, spec.Name, image); err != nil {
		return "", fmt.Errorf("image %s: %w", image, err)
	}
	entrypoint := spec.JobEntrypoint()
	if in, ok := w.Runtime.(ImageInspector); ok && len(entrypoint) == 0 {
		var err error
		if entrypoint, err = in.ImageEntrypoint(ctx, image); err != nil {
			return "", fmt.Errorf("inspect image: %w", err)
		}
	}
	cfg := w.jobConfig(spec, image)
	cfg.Cmd = preDeployCmd(spec.PreDeploy.Command, entrypoint)
	cfg.Labels = map[string]string{
		LabelNode:              w.NodeID,
		LabelPreDeploy:         "true",
		LabelPreDeployWorkload: spec.Name,
		LabelPreDeployDeploy:   strconv.FormatUint(deploy, 10),
		LabelPreDeployTimeout:  strconv.Itoa(spec.PreDeployTimeout()),
	}
	name := "dokforge-" + spec.Name + "-pre-deploy-" + strconv.FormatUint(deploy, 10)
	id, err := w.Runtime.CreateContainer(ctx, name, cfg)
	if err != nil {
		return "", err
	}
	if err := w.Runtime.StartContainer(ctx, id); err != nil {
		if rmErr := w.Runtime.RemoveContainer(ctx, id); rmErr != nil {
			w.Log.Warn("remove the pre-deploy container", "workload", spec.Name, "err", rmErr)
		}
		return "", err
	}
	w.Log.Info("pre-deploy command started", "workload", spec.Name, "deploy", deploy, "container", short(id))
	return id, nil
}

// preDeployCmd is what the command's container runs. An image whose
// entrypoint is a shell with -c, as one Railpack builds is, takes the whole
// command as that shell's argument; otherwise it is read as a cron job's is.
func preDeployCmd(command string, entrypoint []string) []string {
	if len(entrypoint) == 2 && entrypoint[1] == "-c" && strings.HasSuffix(entrypoint[0], "sh") {
		return []string{strings.TrimSpace(command)}
	}
	return cron.Argv(command)
}

// watch wakes the reconciler once a pre-deploy container stops or reaches
// its deadline, rather than leaving it to the next timed pass.
func (w *Workloads) watch(ctx context.Context, id string, deadline time.Time) {
	waiter, ok := w.Runtime.(Waiter)
	if !ok || w.Wake == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.watching[id] {
		return
	}
	if w.watching == nil {
		w.watching = map[string]bool{}
	}
	w.watching[id] = true
	go func() {
		wait, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		_, err := waiter.WaitContainer(wait, id)
		w.mu.Lock()
		delete(w.watching, id)
		w.mu.Unlock()
		if ctx.Err() == nil && (err == nil || errors.Is(wait.Err(), context.DeadlineExceeded)) {
			w.Wake()
		}
	}()
}

// cleanPreDeploys removes pre-deploy containers that are over: all but the
// one of the deploy dokd still asks this node about. One still running is
// left to finish within its timeout, whether its deploy was superseded or its
// workload moved away: a migration stopped halfway is worse than a late one.
func (w *Workloads) cleanPreDeploys(ctx context.Context, d Desired, runs map[string][]docker.Container) error {
	var errs []error
	for name, cs := range runs {
		wanted := slices.ContainsFunc(d.Workloads, func(s workload.Spec) bool { return s.Name == name })
		for _, c := range cs {
			if wanted && d.PreDeployStep[name] == agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN &&
				c.Labels[LabelPreDeployDeploy] == strconv.FormatUint(d.Deploys[name], 10) {
				continue
			}
			if c.Running() {
				secs, _ := strconv.Atoi(c.Labels[LabelPreDeployTimeout])
				overdue := secs > 0 && c.Created > 0 && time.Since(time.Unix(c.Created, 0)) > time.Duration(secs)*time.Second
				if !overdue {
					continue
				}
				if err := w.Runtime.StopContainer(ctx, c.ID, w.StopTimeout); err != nil {
					w.Log.Warn("stop the pre-deploy command", "workload", name, "err", err)
				}
			}
			if err := w.Runtime.RemoveContainer(ctx, c.ID); err != nil {
				errs = append(errs, fmt.Errorf("remove the pre-deploy container of %s: %w", name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// holdForPreDeploy says why a new version of a workload may not roll out
// yet, or "" if it may. failed says the wait is over for good: the command
// failed.
func holdForPreDeploy(step agentv1.PreDeployStep, pre *agentv1.PreDeployStatus, runs []docker.Container) (why string, failed bool) {
	switch step {
	case agentv1.PreDeployStep_PRE_DEPLOY_STEP_RUN:
		switch pre.GetState() {
		case agentv1.PreDeployState_PRE_DEPLOY_STATE_SUCCEEDED:
			return "", false
		case agentv1.PreDeployState_PRE_DEPLOY_STATE_FAILED:
			return "deploy failed: pre-deploy command " + pre.GetMessage(), true
		}
		if m := pre.GetMessage(); m != "" {
			return m, false
		}
		return "running the pre-deploy command", false
	case agentv1.PreDeployStep_PRE_DEPLOY_STEP_WAIT:
		return "waiting for the pre-deploy command on another server", false
	case agentv1.PreDeployStep_PRE_DEPLOY_STEP_FAILED:
		return "deploy failed: the pre-deploy command did not succeed", true
	}
	if slices.ContainsFunc(runs, docker.Container.Running) {
		return "waiting for the pre-deploy command of an earlier deploy", false
	}
	return "", false
}
