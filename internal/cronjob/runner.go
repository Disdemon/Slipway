// Package cronjob runs the cron runs in a node's desired state: each in a
// fresh container made like its service's, with the run's command, which is
// removed once the command ends. See docs/adr/0033-cron-jobs.md.
package cronjob

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/cron"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// Docker is what the runner needs from the Docker daemon. *docker.Client
// implements it.
type Docker interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	WaitContainer(ctx context.Context, id string) (int, error)
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, id string) error
	Logs(ctx context.Context, containerID string, opts docker.LogOptions) (string, error)
}

// Runner runs cron runs, a few at a time.
type Runner struct {
	Docker Docker
	NodeID string
	// Config returns how to make a container like a workload's in the given
	// desired state: from its image, or, with serving, from that of the
	// container serving it. The state is the one that let the run start, so a
	// newer one that holds runs back cannot give it a newer image.
	Config func(ctx context.Context, ds *agentv1.DesiredState, workload string, serving bool) (docker.ContainerConfig, error)
	// Command, if set, returns how a container made so takes a command.
	Command func(ctx context.Context, cfg docker.ContainerConfig, command []string) ([]string, error)
	// Current returns the newest desired state, or nil before one arrives.
	Current func() *agentv1.DesiredState
	// Changed returns a channel that is closed when the desired state changes.
	Changed func() <-chan struct{}
	// OnStatus receives the status of every run in the desired state that
	// has started, whenever one changes.
	OnStatus func([]*agentv1.CronRunStatus)
	Log      *slog.Logger
	// Interval is how often the runner looks again without a change; 5s by
	// default.
	Interval time.Duration
	// MaxRunning is how many runs go at once; 4 by default.
	MaxRunning int
	// StopTimeout is how long a run's container gets to stop when it times
	// out or is cancelled; 10s by default.
	StopTimeout time.Duration
	// Now is dokd's clock, by which it says when a run may start and is
	// told when one did; time.Now by default.
	Now func() time.Time
	// ResultsFile, if set, is where the results of finished runs are kept
	// until dokd has them, so that an agent that restarts does not run their
	// commands again.
	ResultsFile string

	// reporting keeps reports in order: of two made at once, the later one
	// is sent last.
	reporting sync.Mutex

	mu    sync.Mutex
	runs  map[string]*run
	order []string
	wake  chan struct{}
	// settled is the document of the last pass, and going counts by workload
	// the runs that may have, or still make, a container.
	settled *agentv1.DesiredState
	going   map[string]int
	// kept are the results in ResultsFile, by run.
	kept     map[string]*agentv1.CronRunStatus
	keptRead bool
}

type run struct {
	spec   *agentv1.CronRun
	status *agentv1.CronRunStatus
	// cancel stops a run that has started; removed says it left the
	// desired state, so its container goes too.
	cancel  context.CancelFunc
	removed bool
	done    bool
}

func key(jobID string, number uint64) string { return fmt.Sprintf("%s#%d", jobID, number) }

func (r *Runner) defaults() {
	if r.Interval == 0 {
		r.Interval = 5 * time.Second
	}
	if r.MaxRunning == 0 {
		r.MaxRunning = 4
	}
	if r.StopTimeout == 0 {
		r.StopTimeout = 10 * time.Second
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.Log == nil {
		r.Log = slog.Default()
	}
	r.mu.Lock()
	if r.runs == nil {
		r.runs = map[string]*run{}
		r.going = map[string]int{}
		r.wake = make(chan struct{}, 1)
	}
	r.mu.Unlock()
}

// Run runs cron runs until ctx ends. Containers of runs that are going when
// it ends keep running, and are picked up again when it starts.
func (r *Runner) Run(ctx context.Context) {
	r.defaults()
	t := time.NewTicker(r.Interval)
	defer t.Stop()
	for {
		changed := r.Changed()
		r.Sync(ctx)
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-t.C:
		case <-r.wake:
		}
	}
}

// Sync makes one pass: it stops runs that left the desired state, starts
// the ones that may start, and removes containers of runs it does not know.
func (r *Runner) Sync(ctx context.Context) {
	r.defaults()
	ds := r.Current()
	if ds == nil {
		return
	}
	want := map[string]*agentv1.CronRun{}
	var order []string
	for _, c := range ds.GetCronRuns() {
		k := key(c.GetJobId(), c.GetNumber())
		if _, dup := want[k]; !dup {
			want[k] = c
			order = append(order, k)
		}
	}
	now := r.Now()
	started := r.startedContainers(ctx, ds)

	r.mu.Lock()
	r.loadResultsLocked()
	for k, rn := range r.runs {
		if _, ok := want[k]; ok {
			continue
		}
		if rn.cancel != nil && !rn.done {
			rn.removed = true
			rn.cancel()
			r.Log.Info("cron run stopped", "run", k)
		}
		delete(r.runs, k)
	}
	running := 0
	for _, k := range order {
		if rn, ok := r.runs[k]; !ok {
			rn = &run{spec: want[k]}
			if st := r.kept[k]; st != nil {
				rn.status, rn.done = st, true // it ran before the agent restarted
			}
			r.runs[k] = rn
		} else if rn.cancel != nil {
			if !rn.done {
				running++
			}
		} else {
			// Not started: it may have been let go since.
			rn.spec = want[k]
		}
	}
	r.order = order
	r.dropResultsLocked(want)
	for _, k := range order {
		rn := r.runs[k]
		if rn.cancel != nil || rn.done || running >= r.MaxRunning {
			continue
		}
		// A run waiting for a pre-deploy command does not start. One whose
		// container is there started before the agent last did.
		if rn.spec.GetHold() && !started[k] {
			continue
		}
		if nb := rn.spec.GetNotBefore(); nb != nil && nb.AsTime().After(now) {
			continue
		}
		runCtx, cancel := context.WithCancel(ctx)
		rn.cancel = cancel
		running++
		name := rn.spec.GetWorkload()
		r.going[name]++
		go func() {
			defer func() {
				r.mu.Lock()
				r.going[name]--
				r.mu.Unlock()
			}()
			r.execute(runCtx, k, rn, ds)
		}()
	}
	r.mu.Unlock()

	r.removeStrays(ctx)
	r.report()
	r.mu.Lock()
	r.settled = ds
	r.mu.Unlock()
}

// Quiet reports whether no run of a workload is going, nor will start as
// long as ds is the desired state and has none of it.
func (r *Runner) Quiet(ds *agentv1.DesiredState, workload string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settled == ds && r.going[workload] == 0
}

// startedContainers says which of the held runs have a container already.
func (r *Runner) startedContainers(ctx context.Context, ds *agentv1.DesiredState) map[string]bool {
	if !slices.ContainsFunc(ds.GetCronRuns(), (*agentv1.CronRun).GetHold) {
		return nil
	}
	cs, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelCron: "true", reconcile.LabelNode: r.NodeID})
	if err != nil {
		r.Log.Warn("list cron containers", "err", err)
		return nil
	}
	out := map[string]bool{}
	for _, c := range cs {
		out[c.Labels[reconcile.LabelCronRun]] = true
	}
	return out
}

// removeStrays removes the containers of runs that are not in the desired
// state, such as one whose run was cancelled while the agent was down.
func (r *Runner) removeStrays(ctx context.Context) {
	cs, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelCron: "true", reconcile.LabelNode: r.NodeID})
	if err != nil {
		r.Log.Warn("list cron containers", "err", err)
		return
	}
	for _, c := range cs {
		r.mu.Lock()
		rn, ok := r.runs[c.Labels[reconcile.LabelCronRun]]
		keep := ok && !rn.done
		r.mu.Unlock()
		if keep {
			continue
		}
		if err := r.Docker.RemoveContainer(ctx, c.ID); err != nil {
			r.Log.Warn("remove cron container", "container", c.Name(), "err", err)
			continue
		}
		r.Log.Info("cron container removed", "container", c.Name())
	}
}

func (r *Runner) report() {
	if r.OnStatus == nil {
		return
	}
	r.reporting.Lock()
	defer r.reporting.Unlock()
	r.mu.Lock()
	var out []*agentv1.CronRunStatus
	for _, k := range r.order {
		if rn, ok := r.runs[k]; ok && rn.status != nil {
			out = append(out, proto.Clone(rn.status).(*agentv1.CronRunStatus))
		}
	}
	r.mu.Unlock()
	r.OnStatus(out)
}

func (r *Runner) setStatus(k string, rn *run, st *agentv1.CronRunStatus) {
	r.mu.Lock()
	rn.status = st
	if st.GetState() != agentv1.CronRunState_CRON_RUN_STATE_RUNNING {
		rn.done = true
	}
	r.mu.Unlock()
	r.report()
	if rn.done {
		// Another run may start now.
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

// ContainerName is the name of a run's container.
func ContainerName(c *agentv1.CronRun) string {
	return fmt.Sprintf("%s-cron-%s-%d", c.GetWorkload(), c.GetJob(), c.GetNumber())
}

func (r *Runner) execute(ctx context.Context, k string, rn *run, ds *agentv1.DesiredState) {
	spec := rn.spec
	log := r.Log.With("job", spec.GetJob(), "number", spec.GetNumber(), "workload", spec.GetWorkload())
	st := &agentv1.CronRunStatus{JobId: spec.GetJobId(), Number: spec.GetNumber(), State: agentv1.CronRunState_CRON_RUN_STATE_RUNNING}
	fail := func(msg string) {
		st = proto.Clone(st).(*agentv1.CronRunStatus)
		st.State, st.Message = agentv1.CronRunState_CRON_RUN_STATE_FAILED, msg
		log.Warn("cron run failed", "reason", msg)
		r.setStatus(k, rn, st)
	}

	// A run whose container is there already started before the agent
	// last stopped: wait for it again.
	started := r.Now()
	var id string
	var least time.Duration
	cs, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelCronRun: k, reconcile.LabelNode: r.NodeID})
	if err != nil {
		if ctx.Err() == nil {
			fail("could not list containers: " + err.Error())
		}
		return
	}
	if len(cs) > 0 && cs[0].State == "created" {
		// The agent stopped before it started the command, which must not
		// pass for one that ended well.
		r.remove(cs[0].ID, log)
		cs = nil
	}
	if len(cs) > 0 {
		id, least = cs[0].ID, lastLook
		if cs[0].Created > 0 {
			// How long ago, as Docker goes by this server's clock.
			started = started.Add(-max(time.Since(time.Unix(cs[0].Created, 0)), 0))
		}
		log.Info("cron run picked up again", "container", cs[0].Name())
	}
	st.StartedAt = timestamppb.New(started)
	r.setStatus(k, rn, st)

	if id == "" {
		cfg, err := r.Config(ctx, ds, spec.GetWorkload(), spec.GetServing())
		if err != nil {
			if ctx.Err() == nil {
				fail(err.Error())
			}
			return
		}
		cfg.Cmd = spec.GetCommand()
		if r.Command != nil {
			if cfg.Cmd, err = r.Command(ctx, cfg, cfg.Cmd); err != nil {
				if ctx.Err() == nil {
					fail(err.Error())
				}
				return
			}
		}
		if cfg.Labels == nil {
			cfg.Labels = map[string]string{}
		}
		cfg.Labels[reconcile.LabelNode] = r.NodeID
		cfg.Labels[reconcile.LabelCron] = "true"
		cfg.Labels[reconcile.LabelCronRun] = k
		if id, err = r.Docker.CreateContainer(ctx, ContainerName(spec), cfg); err != nil {
			if ctx.Err() == nil {
				fail("could not make the container: " + err.Error())
			}
			return
		}
		if err := r.Docker.StartContainer(ctx, id); err != nil {
			r.remove(id, log)
			if ctx.Err() == nil {
				fail("could not start the command: " + err.Error())
			}
			return
		}
		log.Info("cron run started", "command", strings.Join(spec.GetCommand(), " "))
	}

	timeout := time.Duration(spec.GetTimeoutSeconds()) * time.Second
	waitCtx, cancel := context.WithTimeout(ctx, max(timeout-r.Now().Sub(started), least))
	code, err := r.Docker.WaitContainer(waitCtx, id)
	timedOut := waitCtx.Err() == context.DeadlineExceeded
	cancel()
	if ctx.Err() != nil {
		r.mu.Lock()
		removed := rn.removed
		r.mu.Unlock()
		if removed {
			// Cancelled: replaced by a newer run, or its job deleted.
			r.stop(id, log)
			r.remove(id, log)
		}
		return
	}
	end := &agentv1.CronRunStatus{JobId: st.GetJobId(), Number: st.GetNumber(), StartedAt: st.GetStartedAt()}
	switch {
	case timedOut:
		r.stop(id, log)
		end.State = agentv1.CronRunState_CRON_RUN_STATE_TIMED_OUT
		end.Message = "stopped after " + timeout.String()
	case err != nil:
		end.State = agentv1.CronRunState_CRON_RUN_STATE_FAILED
		end.Message = strings.ToValidUTF8(err.Error(), "")
	case code == 0:
		end.State = agentv1.CronRunState_CRON_RUN_STATE_SUCCEEDED
	default:
		end.State, end.ExitCode = agentv1.CronRunState_CRON_RUN_STATE_FAILED, int32(code)
		if code == 137 {
			end.Message = "killed: it ran out of memory, or was stopped"
		}
	}
	logCtx, logCancel := context.WithTimeout(context.Background(), 30*time.Second)
	out, err := r.Docker.Logs(logCtx, id, docker.LogOptions{Tail: 100_000})
	logCancel()
	if err != nil {
		log.Warn("read cron run output", "err", err)
	}
	end.Output = cron.TrimOutput(stripTimes(out))
	// Before the container goes, which is what says that it ran.
	r.keepResult(k, end)
	r.remove(id, log)
	log.Info("cron run finished", "state", end.GetState().String(), "exit_code", end.GetExitCode())
	r.setStatus(k, rn, end)
}

func (r *Runner) stop(id string, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), r.StopTimeout+30*time.Second)
	defer cancel()
	if err := r.Docker.StopContainer(ctx, id, r.StopTimeout); err != nil {
		log.Warn("stop cron container", "err", err)
	}
}

func (r *Runner) remove(id string, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := r.Docker.RemoveContainer(ctx, id); err != nil && !errors.Is(err, context.Canceled) {
		log.Warn("remove cron container", "err", err)
	}
}

// stripTimes takes the time Docker puts before each line of output off.
func stripTimes(s string) string {
	lines := strings.SplitAfter(s, "\n")
	for i, l := range lines {
		if ts, rest, ok := strings.Cut(l, " "); ok {
			if _, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				lines[i] = rest
			}
		}
	}
	return strings.Join(lines, "")
}
