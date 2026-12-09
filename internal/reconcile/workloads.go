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
	EnsureNetwork(ctx context.Context, name string, labels map[string]string) error
	ConnectNetwork(ctx context.Context, network, containerID string, aliases []string) error
}

// Desired is what a node should run: its workloads and the generation of the
// desired state they came from. Known is false before any state has arrived.
type Desired struct {
	Known      bool
	Generation uint64
	Workloads  []workload.Spec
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
}

// Reconcile makes one pass. A failure on one workload does not stop the
// others; all failures are returned together.
func (w *Workloads) Reconcile(ctx context.Context) error {
	desired := w.Desired()
	if !desired.Known {
		// Never remove anything without knowing what should run.
		return nil
	}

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

	var errs []error
	report := &agentv1.ReportStatusRequest{Generation: desired.Generation}
	wanted := map[string]bool{}
	for _, spec := range specs {
		wanted[spec.Name] = true
		st, err := w.reconcileOne(ctx, spec, byWorkload[spec.Name])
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
	for _, name := range unwanted {
		if err := w.removeAll(ctx, byWorkload[name]); err != nil {
			errs = append(errs, fmt.Errorf("remove workload %s: %w", name, err))
			continue
		}
		w.Log.Info("workload removed", "workload", name)
	}

	if w.OnStatus != nil {
		w.OnStatus(report)
	}
	return errors.Join(errs...)
}

func (w *Workloads) reconcileOne(ctx context.Context, spec workload.Spec, existing []docker.Container) (*agentv1.WorkloadStatus, error) {
	hash := spec.Hash()
	st := &agentv1.WorkloadStatus{Name: spec.Name, SpecHash: hash}
	if err := spec.Validate(); err != nil {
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

	// A new container is needed.
	image := workload.NormalizeImage(spec.Image)
	if err := w.ensureImage(ctx, image); err != nil {
		return st, err
	}
	if len(spec.Ports) > 0 && len(old) > 0 {
		// The old container holds the host ports the new one needs.
		if err := w.removeAll(ctx, old); err != nil {
			return st, err
		}
		old = nil
	}
	name := "slipway-" + spec.Name + "-" + hash[:8]
	id, err := w.Runtime.CreateContainer(ctx, name, w.containerConfig(spec, image, hash))
	if err != nil {
		return st, err
	}
	if err := w.Runtime.StartContainer(ctx, id); err != nil {
		// Remove it so the next pass starts clean.
		if rmErr := w.Runtime.RemoveContainer(ctx, id); rmErr != nil {
			w.Log.Warn("remove container that failed to start", "container", short(id), "err", rmErr)
		}
		return st, fmt.Errorf("start: %w", err)
	}
	w.Log.Info("workload started", "workload", spec.Name, "container", short(id), "image", image)
	st.ContainerId = id
	st.State = agentv1.WorkloadState_WORKLOAD_STATE_RUNNING
	return st, w.removeAll(ctx, old)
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
	for _, v := range spec.Volumes {
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, docker.Mount{
			Type:     "volume",
			Source:   workload.DockerVolumeName(v.Name),
			Target:   v.Path,
			ReadOnly: v.ReadOnly,
		})
	}
	return cfg
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return strings.TrimSpace(id)
}
