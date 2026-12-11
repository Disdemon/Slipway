package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/workload"
)

// Labels on every container the agent creates. See
// docs/adr/0003-running-workloads-with-docker.md.
const (
	LabelManaged  = "slipway.managed"
	LabelNode     = "slipway.node"
	LabelWorkload = "slipway.workload"
	LabelSpecHash = "slipway.spec-hash"
	// LabelDiscard marks a volume that is removed once no desired workload
	// uses it, such as a preview environment's. See
	// docs/adr/0009-preview-environments.md.
	LabelDiscard = "slipway.discard"
)

// Runtime is the container runtime the reconciler drives. *docker.Client
// implements it.
type Runtime interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, id string) error
	ListVolumes(ctx context.Context, labels map[string]string) ([]docker.Volume, error)
	RemoveVolume(ctx context.Context, name string) error
	EnsureNetwork(ctx context.Context, name string, labels map[string]string) error
	ConnectNetwork(ctx context.Context, network, containerID string, aliases []string) error
	InspectContainer(ctx context.Context, id string) (docker.ContainerDetails, error)
}

// Desired is what a node should run: its workloads and the generation of the
// desired state they came from. Known is false before any state has arrived.
type Desired struct {
	Known      bool
	Generation uint64
	Workloads  []workload.Spec
	// Deploys gives the deploy number of each workload's spec, by name.
	Deploys map[string]uint64
	// Discard names the workloads whose volumes are thrown away once no
	// desired workload uses them.
	Discard map[string]bool
	// Routes are the domains the edge proxy serves.
	Routes []*agentv1.Route
	// ACMEEmail is the contact address for certificate authorities.
	ACMEEmail string
}

// DesiredFrom converts a desired-state document. A nil document means none
// has arrived yet.
func DesiredFrom(ds *agentv1.DesiredState) Desired {
	if ds == nil {
		return Desired{}
	}
	d := Desired{
		Known:      true,
		Generation: ds.GetGeneration(),
		Routes:     ds.GetRoutes(),
		ACMEEmail:  ds.GetProxy().GetAcmeEmail(),
	}
	for _, w := range ds.GetWorkloads() {
		d.Workloads = append(d.Workloads, workload.FromProto(w))
		if w.GetDeploy() != 0 {
			if d.Deploys == nil {
				d.Deploys = map[string]uint64{}
			}
			d.Deploys[w.GetName()] = w.GetDeploy()
		}
		if w.GetDiscardVolumes() {
			if d.Discard == nil {
				d.Discard = map[string]bool{}
			}
			d.Discard[w.GetName()] = true
		}
	}
	return d
}

// Workloads makes the containers on a node match its desired workloads.
type Workloads struct {
	Runtime Runtime
	NodeID  string
	// Desired returns the current desired state.
	Desired func() Desired
	// Network, if set, is the Docker network every workload joins under its
	// name, so the edge proxy can reach it.
	Network string
	// OnStatus, if set, receives the status after every pass.
	OnStatus func(*agentv1.ReportStatusRequest)
	Log      *slog.Logger
	// StopTimeout is how long a container gets to stop before it is killed.
	StopTimeout time.Duration
	// PullTimeout bounds one image pull.
	PullTimeout time.Duration
	// Probe checks a new container's health; HTTPProbe by default.
	Probe func(context.Context, ProbeTarget) error
	// ProbeInterval and MinUptime default to DefaultProbeInterval and
	// DefaultMinUptime.
	ProbeInterval time.Duration
	MinUptime     time.Duration
	// OnSwitch, if set, is called when a new container has passed its health
	// check and is about to replace the old one, so the edge proxy can move
	// traffic to it first.
	OnSwitch func(context.Context) error

	mu sync.Mutex
	// serving is the container name that serves each workload.
	serving map[string]string
	// failed remembers rollouts that failed, so they are not retried until
	// the desired state changes.
	failed map[string]failure
	// discard is the desired state's Discard, for the containers it creates.
	discard map[string]bool
	// captured holds the output of a container that failed its rollout,
	// read before it was removed, until the failure is recorded.
	captured map[string]string
}

type failure struct {
	hash    string
	deploy  uint64
	message string
	// logs is the end of the failed container's output, kept because the
	// container itself is removed.
	logs string
}

// FailedLogLines is how much of a failed container's output is kept.
const FailedLogLines = 300

// LogReader reads a container's output. *docker.Client implements it; a
// Runtime that does not keeps no logs of failed rollouts.
type LogReader interface {
	Logs(ctx context.Context, containerID string, opts docker.LogOptions) (string, error)
}

// FailedLogs returns the end of the output of the container whose rollout
// failed last, and that rollout's deploy number; ok is false if the
// workload's last rollout did not fail.
func (w *Workloads) FailedLogs(name string) (deploy uint64, logs string, ok bool) {
	f, ok := w.failure(name)
	return f.deploy, f.logs, ok
}

// Serving returns the name of the container serving a workload, or "" if
// none passed its health check.
func (w *Workloads) Serving(name string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.serving[name]
}

func (w *Workloads) setServing(name, container string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.serving == nil {
		w.serving = map[string]string{}
	}
	if container == "" {
		delete(w.serving, name)
	} else {
		w.serving[name] = container
	}
}

// Reconcile makes one pass. A failure on one workload does not stop the
// others; all failures are returned together.
func (w *Workloads) Reconcile(ctx context.Context) error {
	desired := w.Desired()
	if !desired.Known {
		// Never remove anything without knowing what should run.
		return nil
	}
	w.mu.Lock()
	w.discard = desired.Discard
	w.mu.Unlock()

	containers, err := w.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelNode: w.NodeID})
	if err != nil {
		err = fmt.Errorf("list containers: %w", err)
		// Say why nothing is happening, rather than leave workloads pending.
		if w.OnStatus != nil {
			report := &agentv1.ReportStatusRequest{Generation: desired.Generation}
			for _, spec := range desired.Workloads {
				report.Workloads = append(report.Workloads, &agentv1.WorkloadStatus{
					Name:     spec.Name,
					State:    agentv1.WorkloadState_WORKLOAD_STATE_FAILED,
					Message:  err.Error(),
					SpecHash: spec.Hash(),
				})
			}
			w.OnStatus(report)
		}
		return err
	}
	if w.Network != "" {
		if err := w.Runtime.EnsureNetwork(ctx, w.Network, map[string]string{LabelManaged: "true"}); err != nil {
			return err
		}
	}
	byWorkload := map[string][]docker.Container{}
	for _, c := range containers {
		name := c.Labels[LabelWorkload]
		byWorkload[name] = append(byWorkload[name], c)
	}

	specs := slices.Clone(desired.Workloads)
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	routes := firstRoutes(desired.Routes)
	// Before any rollout moves traffic, know what serves every workload, so
	// the proxy configuration a rollout loads leaves the others' routes be.
	for _, spec := range specs {
		w.setServing(spec.Name, servingContainer(spec.Hash(), byWorkload[spec.Name]))
	}

	var errs []error
	report := &agentv1.ReportStatusRequest{Generation: desired.Generation}
	wanted := map[string]bool{}
	for _, spec := range specs {
		wanted[spec.Name] = true
		st, err := w.reconcileOne(ctx, spec, desired.Deploys[spec.Name], routes[spec.Name], byWorkload[spec.Name])
		if err != nil {
			errs = append(errs, fmt.Errorf("workload %s: %w", spec.Name, err))
			if st.State == agentv1.WorkloadState_WORKLOAD_STATE_UNSPECIFIED {
				st.State = agentv1.WorkloadState_WORKLOAD_STATE_FAILED
			}
			st.Message = err.Error()
		}
		report.Workloads = append(report.Workloads, st)
	}

	// Remove what is no longer wanted. Sorted for predictable logs.
	var unwanted []string
	for name := range byWorkload {
		if !wanted[name] {
			unwanted = append(unwanted, name)
		}
	}
	sort.Strings(unwanted)
	w.mu.Lock()
	for name := range w.serving {
		if !wanted[name] {
			delete(w.serving, name)
		}
	}
	for name := range w.failed {
		if !wanted[name] {
			delete(w.failed, name)
		}
	}
	w.mu.Unlock()
	for _, name := range unwanted {
		if err := w.removeAll(ctx, byWorkload[name]); err != nil {
			errs = append(errs, fmt.Errorf("remove workload %s: %w", name, err))
			continue
		}
		w.Log.Info("workload removed", "workload", name)
	}
	if err := w.removeDiscarded(ctx, wanted); err != nil {
		errs = append(errs, err)
	}

	if w.OnStatus != nil {
		w.OnStatus(report)
	}
	return errors.Join(errs...)
}

func (w *Workloads) reconcileOne(ctx context.Context, spec workload.Spec, deploy uint64, r route, existing []docker.Container) (*agentv1.WorkloadStatus, error) {
	hash := spec.Hash()
	st := &agentv1.WorkloadStatus{Name: spec.Name}
	if err := spec.Validate(); err != nil {
		st.SpecHash = hash
		return st, fmt.Errorf("invalid spec, leaving containers as they are: %w", err)
	}

	var current, old []docker.Container
	for _, c := range existing {
		if c.Labels[LabelSpecHash] == hash {
			current = append(current, c)
		} else {
			old = append(old, c)
		}
	}

	// The current spec already has a container: keep one, preferring a
	// running one, and clear out the rest.
	if len(current) > 0 {
		keep := current[0]
		for _, c := range current {
			if c.Running() {
				keep = c
				break
			}
		}
		for _, c := range current {
			if c.ID != keep.ID {
				old = append(old, c)
			}
		}
		w.clearFailure(spec.Name)
		w.setServing(spec.Name, keep.Name())
		st.SpecHash = hash
		st.ContainerId = keep.ID
		switch {
		case keep.State == "restarting":
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_STARTING
			st.Message = "container is restarting"
		case keep.Running():
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
		default:
			if err := w.Runtime.StartContainer(ctx, keep.ID); err != nil {
				st.State = agentv1.WorkloadState_WORKLOAD_STATE_STOPPED
				return st, fmt.Errorf("start: %w", err)
			}
			w.Log.Info("workload restarted", "workload", spec.Name, "container", short(keep.ID))
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
		}
		if err := w.joinNetwork(ctx, spec, keep); err != nil {
			return st, err
		}
		return st, w.removeAll(ctx, old)
	}

	// Until a new container passes its health check, an old one that runs
	// still serves the workload.
	previous := w.describeOld(st, old)
	w.setServing(spec.Name, previous)

	if f, ok := w.failure(spec.Name); ok && f.hash == hash && f.deploy == deploy {
		// Tried and failed: wait for a new desired state.
		w.reportFailure(st, f)
		return st, nil
	}

	id, err := w.rollout(ctx, spec, hash, r, old)
	if id == "" && err != nil {
		f := failure{hash: hash, deploy: deploy, message: err.Error()}
		w.mu.Lock()
		f.logs = w.captured[spec.Name]
		delete(w.captured, spec.Name)
		if w.failed == nil {
			w.failed = map[string]failure{}
		}
		w.failed[spec.Name] = f
		w.mu.Unlock()
		w.Log.Warn("rollout failed", "workload", spec.Name, "deploy", deploy, "err", err)
		w.setServing(spec.Name, w.describeOld(st, old))
		w.reportFailure(st, f)
		return st, errors.New(st.Message)
	}
	w.clearFailure(spec.Name)
	st.SpecHash = hash
	st.ContainerId = id
	st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
	return st, err
}

// describeOld fills in the status from the old container that still runs,
// if any, and returns its name.
func (w *Workloads) describeOld(st *agentv1.WorkloadStatus, old []docker.Container) string {
	for _, c := range old {
		if c.Running() {
			st.SpecHash = c.Labels[LabelSpecHash]
			st.ContainerId = c.ID
			st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
			return c.Name()
		}
	}
	st.SpecHash, st.ContainerId, st.State = "", "", agentv1.WorkloadState_WORKLOAD_STATE_UNSPECIFIED
	return ""
}

func (w *Workloads) reportFailure(st *agentv1.WorkloadStatus, f failure) {
	st.FailedSpecHash = f.hash
	st.FailedDeploy = f.deploy
	st.FailedMessage = f.message
	st.Message = "deploy failed: " + f.message
	if st.State == agentv1.WorkloadState_WORKLOAD_STATE_UNSPECIFIED {
		st.State = agentv1.WorkloadState_WORKLOAD_STATE_FAILED
	}
}

func (w *Workloads) failure(name string) (failure, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, ok := w.failed[name]
	return f, ok
}

func (w *Workloads) clearFailure(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.failed, name)
}

// servingContainer picks the container that serves a workload: one running
// the desired spec, or else one still running an older spec.
func servingContainer(hash string, containers []docker.Container) string {
	fallback := ""
	for _, c := range containers {
		if !c.Running() {
			continue
		}
		if c.Labels[LabelSpecHash] == hash {
			return c.Name()
		}
		if fallback == "" {
			fallback = c.Name()
		}
	}
	return fallback
}

// firstRoutes returns each workload's first route by domain, which default
// health checks use.
func firstRoutes(routes []*agentv1.Route) map[string]route {
	out := map[string]route{}
	for _, r := range routes {
		cur, ok := out[r.GetWorkload()]
		if !ok || r.GetDomain() < cur.domain {
			out[r.GetWorkload()] = route{domain: r.GetDomain(), port: int(r.GetPort())}
		}
	}
	return out
}

// removeDiscarded removes the volumes labeled to be thrown away whose
// workload is no longer wanted. A volume still in use, by a container that
// is going away, is tried again on the next pass.
func (w *Workloads) removeDiscarded(ctx context.Context, wanted map[string]bool) error {
	volumes, err := w.Runtime.ListVolumes(ctx, map[string]string{LabelManaged: "true", LabelNode: w.NodeID, LabelDiscard: "true"})
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	sort.Slice(volumes, func(i, j int) bool { return volumes[i].Name < volumes[j].Name })
	for _, v := range volumes {
		if wanted[v.Labels[LabelWorkload]] {
			continue
		}
		if err := w.Runtime.RemoveVolume(ctx, v.Name); err != nil {
			w.Log.Warn("volume not removed yet", "volume", v.Name, "err", err)
			continue
		}
		w.Log.Info("volume removed", "volume", v.Name, "workload", v.Labels[LabelWorkload])
	}
	return nil
}

// joinNetwork attaches a container created before workloads joined the
// network. It needs no restart.
func (w *Workloads) joinNetwork(ctx context.Context, spec workload.Spec, c docker.Container) error {
	if w.Network == "" || c.OnNetwork(w.Network) {
		return nil
	}
	if err := w.Runtime.ConnectNetwork(ctx, w.Network, c.ID, []string{spec.Name}); err != nil {
		return err
	}
	w.Log.Info("workload joined network", "workload", spec.Name, "network", w.Network)
	return nil
}

func (w *Workloads) ensureImage(ctx context.Context, image string) error {
	ok, err := w.Runtime.ImageExists(ctx, image)
	if err != nil {
		return fmt.Errorf("inspect image: %w", err)
	}
	if ok {
		return nil
	}
	if workload.IsBuiltImage(image) {
		return fmt.Errorf("image %s is not on this server; it was built on another one. Build the service again with slip deploy", image)
	}
	w.Log.Info("pulling image", "image", image)
	pullCtx := ctx
	if w.PullTimeout > 0 {
		var cancel context.CancelFunc
		pullCtx, cancel = context.WithTimeout(ctx, w.PullTimeout)
		defer cancel()
	}
	return w.Runtime.PullImage(pullCtx, image)
}

// removeAll stops each container gracefully, then removes it.
func (w *Workloads) removeAll(ctx context.Context, containers []docker.Container) error {
	var errs []error
	for _, c := range containers {
		if c.Running() {
			if err := w.Runtime.StopContainer(ctx, c.ID, w.StopTimeout); err != nil {
				w.Log.Warn("stop container", "container", short(c.ID), "err", err)
			}
		}
		if err := w.Runtime.RemoveContainer(ctx, c.ID); err != nil {
			errs = append(errs, fmt.Errorf("remove container %s: %w", short(c.ID), err))
		}
	}
	return errors.Join(errs...)
}

func (w *Workloads) containerConfig(spec workload.Spec, image, hash string) docker.ContainerConfig {
	cfg := docker.ContainerConfig{
		Image: image,
		Cmd:   spec.Command,
		Labels: map[string]string{
			LabelManaged:  "true",
			LabelNode:     w.NodeID,
			LabelWorkload: spec.Name,
			LabelSpecHash: hash,
		},
		HostConfig: docker.HostConfig{
			RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"},
			Memory:        spec.MemoryBytes,
			NanoCPUs:      spec.CPUMillis * 1_000_000,
		},
	}
	if w.Network != "" {
		cfg.HostConfig.NetworkMode = w.Network
		cfg.NetworkingConfig = &docker.NetworkingConfig{EndpointsConfig: map[string]docker.EndpointSettings{
			w.Network: {Aliases: []string{spec.Name}},
		}}
	}
	for k, v := range spec.Env {
		cfg.Env = append(cfg.Env, k+"="+v)
	}
	sort.Strings(cfg.Env)

	for _, p := range spec.Normalized().Ports {
		key := strconv.Itoa(p.ContainerPort) + "/" + p.Protocol
		if cfg.ExposedPorts == nil {
			cfg.ExposedPorts = map[string]struct{}{}
			cfg.HostConfig.PortBindings = map[string][]docker.PortBinding{}
		}
		cfg.ExposedPorts[key] = struct{}{}
		cfg.HostConfig.PortBindings[key] = append(cfg.HostConfig.PortBindings[key],
			docker.PortBinding{HostIP: p.HostIP, HostPort: strconv.Itoa(p.HostPort)})
	}
	w.mu.Lock()
	discard := w.discard[spec.Name]
	w.mu.Unlock()
	for _, v := range spec.Volumes {
		m := docker.Mount{
			Type:     "volume",
			Source:   workload.DockerVolumeName(v.Name),
			Target:   v.Path,
			ReadOnly: v.ReadOnly,
		}
		if discard {
			// Docker creates the volume with these labels on first use.
			m.VolumeOptions = &docker.VolumeOptions{Labels: map[string]string{
				LabelManaged: "true", LabelNode: w.NodeID, LabelWorkload: spec.Name, LabelDiscard: "true",
			}}
		}
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, m)
	}
	return cfg
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return strings.TrimSpace(id)
}

// MaxLogLines caps the lines Logs returns, and MaxSearchLines the lines a
// search reads; DefaultSearchLines is what it reads when not told.
const (
	MaxLogLines        = 1000
	MaxSearchLines     = 20_000
	DefaultSearchLines = 5000
)

// Logs answers a request for a workload's recent output: its newest
// container's, and, if its last rollout failed, the failed container's kept
// output. A workload this node does not run is an error.
func (w *Workloads) Logs(ctx context.Context, req *agentv1.LogsRequest) (*agentv1.LogsReply, error) {
	name := req.GetWorkload()
	known := false
	for _, spec := range w.Desired().Workloads {
		known = known || spec.Name == name
	}
	if !known {
		return nil, fmt.Errorf("no workload %q on this node", name)
	}
	reader, ok := w.Runtime.(LogReader)
	if !ok {
		return nil, errors.New("the container runtime cannot read logs")
	}
	lines := int(min(max(req.GetLines(), 1), MaxLogLines))
	opts := docker.LogOptions{Tail: lines}
	if s := req.GetSince(); s != "" {
		since, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return nil, fmt.Errorf("since %q is not an RFC 3339 time", s)
		}
		opts.Since = since
	}
	query := strings.ToLower(strings.TrimSpace(req.GetQuery()))
	if query != "" {
		opts.Tail = int(min(req.GetSearchLines(), MaxSearchLines))
		if opts.Tail == 0 {
			opts.Tail = DefaultSearchLines
		}
	}

	out := &agentv1.LogsReply{}
	if deploy, logs, failed := w.FailedLogs(name); failed {
		out.FailedDeploy, out.FailedLogs = deploy, logs
	}
	cs, err := w.Runtime.ListContainers(ctx, map[string]string{LabelNode: w.NodeID, LabelWorkload: name})
	if err != nil {
		return nil, err
	}
	// The serving container if there is one, else any, preferring one
	// that runs.
	var pick *docker.Container
	serving := w.Serving(name)
	for i := range cs {
		c := &cs[i]
		if serving != "" && slices.Contains(c.Names, "/"+serving) {
			pick = c
			break
		}
		if pick == nil || (!pick.Running() && c.Running()) {
			pick = c
		}
	}
	if pick == nil {
		return out, nil
	}
	logs, err := reader.Logs(ctx, pick.ID, opts)
	if err != nil {
		return nil, err
	}
	out.Logs, out.ContainerState = filterLogs(logs, opts.Since, query, lines), pick.State
	return out, nil
}

// filterLogs keeps the lines after since (Docker's since is inclusive) that
// contain query, and of those the last max. Each line starts with its time.
func filterLogs(logs string, since time.Time, query string, max int) string {
	if since.IsZero() && query == "" {
		return logs
	}
	var kept []string
	for line := range strings.SplitAfterSeq(logs, "\n") {
		if line == "" {
			continue
		}
		if !since.IsZero() {
			stamp, _, _ := strings.Cut(line, " ")
			if t, err := time.Parse(time.RFC3339Nano, stamp); err == nil && !t.After(since) {
				continue
			}
		}
		if query != "" && !strings.Contains(strings.ToLower(line), query) {
			continue
		}
		kept = append(kept, line)
	}
	if len(kept) > max {
		kept = kept[len(kept)-max:]
	}
	return strings.Join(kept, "")
}
