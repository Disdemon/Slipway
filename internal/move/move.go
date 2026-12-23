// Package move carries a service's files from one node to another, directly
// between their agents over the mesh. The old node hands out the files in
// the service's volumes once nothing uses them; the new one unpacks them
// into volumes of its own, reads them back and compares. Nothing on the old
// node is changed. slipd says which node does what, and when. See
// docs/adr/0060-moving-a-service.md.
package move

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/fileutil"
	"github.com/Disdemon/Slipway/internal/reconcile"
)

const (
	// volumesDir is where the helper container mounts the volumes.
	volumesDir = "/volumes"
	// LabelMove marks a volume a move made, with the service and the move:
	// <service id>/<number>.
	LabelMove = "slipway.move"
	// LabelHelper marks a move's helper container with its workload.
	LabelHelper = "slipway.move-helper"
	// spare is the disk a move leaves free on the new node.
	spare = 1 << 30
)

// Docker is what moves need from the Docker daemon. *docker.Client
// implements it.
type Docker interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	ContainersWithVolume(ctx context.Context, name string) ([]docker.Container, error)
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	WaitContainer(ctx context.Context, id string) (int, error)
	RemoveContainer(ctx context.Context, id string) error
	InspectContainer(ctx context.Context, id string) (docker.ContainerDetails, error)
	Logs(ctx context.Context, containerID string, opts docker.LogOptions) (string, error)
	GetVolume(ctx context.Context, name string) (docker.Volume, error)
	CreateVolume(ctx context.Context, name string, labels map[string]string) error
	RemoveVolume(ctx context.Context, name string) error
	ArchiveFrom(ctx context.Context, containerID, path string) (io.ReadCloser, error)
	ExtractTo(ctx context.Context, containerID, dir string, r io.Reader) error
}

// Mover does a node's part of the moves in its desired state.
type Mover struct {
	Docker  Docker
	NodeID  string
	Current func() *agentv1.DesiredState
	// Changed returns a channel that is closed when the desired state changes.
	Changed func() <-chan struct{}
	// TLSFiles returns the cluster CA and the node's certificate and key.
	TLSFiles func() (caPEM, certPEM, keyPEM []byte, err error)
	// MeshReady reports whether the node's mesh address is up.
	MeshReady func() bool
	// Image gets an image ready to run, from a builder's registry if source
	// is set.
	Image func(ctx context.Context, image, source string) error
	// Free returns the free disk for volumes, or 0 when not known.
	Free func() uint64
	// Quiet reports whether whatever starts containers on this node has
	// finished with ds as the desired state, and is starting none of a
	// workload that ds does not run. Without it, only the containers that are
	// there count.
	Quiet func(ds *agentv1.DesiredState, workload string) bool
	// Dir remembers finished copies, so that one is never made again over
	// files the service may be using by then.
	Dir string
	// OnStatus receives the status of every move the node has a part in.
	OnStatus func([]*agentv1.MoveStatus)
	Log      *slog.Logger
	// Interval is how often the mover looks again without a change; 5s by
	// default. Patience is how long the new node waits for the old one to
	// answer, or to have stopped the service, 5m by default; Stall how long
	// a copy may make no progress, 2m by default.
	Interval, Patience, Stall time.Duration
	// listen and dial replace the network in tests.
	listen func(addr string) (net.Listener, error)
	dial   func(ctx context.Context, network, addr string) (net.Conn, error)

	mu     sync.Mutex
	jobs   map[key]*job
	server *http.Server
	addr   string
}

type key struct {
	workload string
	id       string
	step     agentv1.MoveStep
}

type job struct {
	cancel context.CancelFunc
	status *agentv1.MoveStatus
}

func keyOf(m *agentv1.Move) key { return key{m.GetWorkload(), m.GetId(), m.GetStep()} }

func (m *Mover) defaults() {
	if m.Interval == 0 {
		m.Interval = 5 * time.Second
	}
	if m.Patience == 0 {
		m.Patience = 5 * time.Minute
	}
	if m.Stall == 0 {
		m.Stall = 2 * time.Minute
	}
	if m.Log == nil {
		m.Log = slog.Default()
	}
	if m.listen == nil {
		m.listen = func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }
	}
	if m.jobs == nil {
		m.jobs = map[key]*job{}
	}
}

// Run does the node's moves until ctx is done.
func (m *Mover) Run(ctx context.Context) {
	m.defaults()
	defer m.serve("")
	for {
		changed := m.Changed()
		m.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(m.Interval):
		}
	}
}

// pass starts the jobs the desired state has, stops those it no longer has,
// and listens for the other node while this one has files to hand out.
func (m *Mover) pass(ctx context.Context) {
	ds := m.Current()
	if ds == nil {
		return
	}
	wanted := map[key]bool{}
	sending := false
	for _, mv := range ds.GetMoves() {
		k := keyOf(mv)
		wanted[k] = true
		switch mv.GetStep() {
		case agentv1.MoveStep_MOVE_STEP_MEASURE:
			sending = true
		case agentv1.MoveStep_MOVE_STEP_SEND:
			sending = true
			m.start(ctx, k, mv, m.halt)
		case agentv1.MoveStep_MOVE_STEP_RELEASE:
			m.start(ctx, k, mv, m.release)
		case agentv1.MoveStep_MOVE_STEP_PREPARE:
			m.start(ctx, k, mv, m.prepare)
		case agentv1.MoveStep_MOVE_STEP_RECEIVE:
			m.start(ctx, k, mv, m.receive)
		case agentv1.MoveStep_MOVE_STEP_CLEANUP:
			m.start(ctx, k, mv, m.cleanup)
		}
	}
	m.mu.Lock()
	gone := false
	for k, j := range m.jobs {
		if !wanted[k] {
			j.cancel()
			delete(m.jobs, k)
			gone = true
		}
	}
	m.mu.Unlock()
	if gone {
		m.publish()
	}
	addr := ""
	if sending && ds.GetMesh().GetNodeAddress() != "" && (m.MeshReady == nil || m.MeshReady()) {
		addr = net.JoinHostPort(ds.GetMesh().GetNodeAddress(), strconv.Itoa(Port))
	}
	m.serve(addr)
}

// start runs a job once.
func (m *Mover) start(ctx context.Context, k key, mv *agentv1.Move, run func(context.Context, *agentv1.Move, func(func(*agentv1.MoveStatus))) error) {
	m.mu.Lock()
	if _, ok := m.jobs[k]; ok {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	j := &job{cancel: cancel, status: &agentv1.MoveStatus{Workload: k.workload, Number: mv.GetNumber(), Id: k.id, Step: k.step,
		State: agentv1.MoveState_MOVE_STATE_RUNNING}}
	m.jobs[k] = j
	m.mu.Unlock()
	m.publish()
	update := func(edit func(*agentv1.MoveStatus)) {
		m.mu.Lock()
		st := &agentv1.MoveStatus{Workload: k.workload, Number: mv.GetNumber(), Id: k.id, Step: k.step, State: j.status.GetState(),
			Bytes: j.status.GetBytes(), TotalBytes: j.status.GetTotalBytes(), Files: j.status.GetFiles()}
		edit(st)
		j.status = st
		m.mu.Unlock()
		m.publish()
	}
	go func() {
		defer cancel()
		err := run(ctx, mv, update)
		if ctx.Err() != nil {
			return // no longer wanted, or the agent is stopping
		}
		if err != nil {
			m.Log.Warn("move: step failed", "workload", k.workload, "number", mv.GetNumber(), "step", k.step, "err", err)
			update(func(st *agentv1.MoveStatus) { st.State, st.Message = agentv1.MoveState_MOVE_STATE_FAILED, err.Error() })
			return
		}
		m.Log.Info("move: step done", "workload", k.workload, "number", mv.GetNumber(), "step", k.step)
		update(func(st *agentv1.MoveStatus) { st.State = agentv1.MoveState_MOVE_STATE_DONE })
	}()
}

func (m *Mover) publish() {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*agentv1.MoveStatus, 0, len(m.jobs))
	for _, mv := range m.Current().GetMoves() {
		if j, ok := m.jobs[keyOf(mv)]; ok {
			out = append(out, j.status)
		}
	}
	if m.OnStatus != nil {
		m.OnStatus(out)
	}
}

// helper creates a container with the service's volumes mounted under
// /volumes. It only has to exist for its files to be read and written.
func (m *Mover) helper(ctx context.Context, mv *agentv1.Move, readOnly bool, cmd ...string) (string, error) {
	if err := m.helperImage(ctx); err != nil {
		return "", err
	}
	if len(cmd) == 0 {
		cmd = []string{"true"}
	}
	cfg := docker.ContainerConfig{
		Image:      HelperImage,
		Cmd:        cmd,
		Labels:     map[string]string{reconcile.LabelManaged: "true", LabelHelper: mv.GetWorkload()},
		HostConfig: docker.HostConfig{NetworkMode: "none"},
	}
	for _, v := range mv.GetVolumes() {
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, docker.Mount{
			Type: "volume", Source: v.GetVolume(), Target: volumesDir + "/" + v.GetName(), ReadOnly: readOnly})
	}
	name := fmt.Sprintf("slipway-move-%s-%d-%d", mv.GetWorkload(), mv.GetNumber(), time.Now().UnixNano())
	id, err := m.Docker.CreateContainer(ctx, name, cfg)
	if err != nil {
		return "", fmt.Errorf("create the helper container: %w", err)
	}
	return id, nil
}

func (m *Mover) helperImage(ctx context.Context) error {
	ok, err := m.Docker.ImageExists(ctx, HelperImage)
	if err != nil || ok {
		return err
	}
	if err := m.Docker.PullImage(ctx, HelperImage); err != nil {
		return fmt.Errorf("pull %s: %w", HelperImage, err)
	}
	return nil
}

func (m *Mover) removeHelper(id string) {
	// Not the job's context: the container goes even when the job was
	// canceled.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := m.Docker.RemoveContainer(ctx, id); err != nil {
		m.Log.Warn("move: remove the helper container", "container", id, "err", err)
	}
}

// removeOldHelpers removes the helpers an agent that stopped mid-move left,
// which hold the volumes.
func (m *Mover) removeOldHelpers(ctx context.Context, workload string) error {
	left, err := m.Docker.ListContainers(ctx, map[string]string{LabelHelper: workload})
	if err != nil {
		return err
	}
	for _, c := range left {
		if err := m.Docker.RemoveContainer(ctx, c.ID); err != nil {
			return fmt.Errorf("remove an old helper container: %w", err)
		}
	}
	return nil
}

// finished is what a node remembers of a complete copy it received.
type finished struct {
	ServiceID string `json:"service_id"`
	MoveID    string `json:"move_id"`
	Bytes     uint64 `json:"bytes"`
	Files     uint64 `json:"files"`
}

func (m *Mover) finishedFile(workload string) string {
	return filepath.Join(m.Dir, workload+".json")
}

// finishedCopy returns what is remembered of this very move's copy, if that
// is still there.
func (m *Mover) finishedCopy(ctx context.Context, mv *agentv1.Move) (finished, bool, error) {
	b, err := os.ReadFile(m.finishedFile(mv.GetWorkload()))
	if errors.Is(err, os.ErrNotExist) {
		return finished{}, false, nil
	}
	if err != nil {
		return finished{}, false, err
	}
	var f finished
	if err := json.Unmarshal(b, &f); err != nil {
		return finished{}, false, fmt.Errorf("read %s: %w", m.finishedFile(mv.GetWorkload()), err)
	}
	if f.ServiceID != mv.GetServiceId() || f.MoveID == "" || f.MoveID != mv.GetId() {
		return f, false, nil
	}
	for _, v := range mv.GetVolumes() {
		vol, err := m.Docker.GetVolume(ctx, v.GetVolume())
		if err != nil && !errors.Is(err, errNotFound) {
			return f, false, err
		}
		if _, this := mine(vol, mv); !this {
			return f, false, nil
		}
	}
	return f, true, nil
}

// forgetCopy forgets a copy of a service that is about to be deleted.
func (m *Mover) forgetCopy(mv *agentv1.Move) error {
	file := m.finishedFile(mv.GetWorkload())
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f finished
	if json.Unmarshal(b, &f) == nil && f.ServiceID != mv.GetServiceId() {
		return nil // another service's, which has the name now
	}
	return os.Remove(file)
}

func (m *Mover) rememberCopy(mv *agentv1.Move, files, bytes uint64) error {
	b, err := json.Marshal(finished{ServiceID: mv.GetServiceId(), MoveID: mv.GetId(), Bytes: bytes, Files: files})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return err
	}
	return fileutil.WriteAtomic(m.finishedFile(mv.GetWorkload()), b, 0o600)
}

func checkVolumes(mv *agentv1.Move) error {
	for _, v := range mv.GetVolumes() {
		if n := v.GetName(); n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\\") || v.GetVolume() == "" {
			return fmt.Errorf("volume %q cannot be moved", n)
		}
	}
	return nil
}

// users names the containers that use one of the volumes, helpers left out:
// all of them, or the running ones only.
func (m *Mover) users(ctx context.Context, mv *agentv1.Move, running bool) ([]string, error) {
	var out []string
	for _, v := range mv.GetVolumes() {
		list, err := m.Docker.ContainersWithVolume(ctx, v.GetVolume())
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			if _, ok := c.Labels[LabelHelper]; !ok && (c.Running() || !running) {
				out = append(out, c.Name())
			}
		}
	}
	return out, nil
}

var errNotFound = docker.ErrNotFound

// inUse says why a service may still run here, or could yet start: nothing if
// it does not and cannot, for as long as the desired state stays as it is.
// With gone, the service has no business here any more, so containers of it
// that are stopped count too.
func (m *Mover) inUse(ctx context.Context, mv *agentv1.Move, gone bool) (string, error) {
	ds := m.Current()
	for _, w := range ds.GetWorkloads() {
		if w.GetName() == mv.GetWorkload() && (gone || w.GetStopped() == "") {
			return "this server has not been told to stop it yet", nil
		}
	}
	if m.Quiet != nil && !m.Quiet(ds, mv.GetWorkload()) {
		return "this server is still stopping it", nil
	}
	list, err := m.Docker.ListContainers(ctx, map[string]string{reconcile.LabelNode: m.NodeID, reconcile.LabelWorkload: mv.GetWorkload()})
	if err != nil {
		return "", err
	}
	for _, c := range list {
		if gone || c.Running() {
			return "its container " + c.Name() + " has not stopped", nil
		}
	}
	list, err = m.Docker.ListContainers(ctx, map[string]string{reconcile.LabelNode: m.NodeID, reconcile.LabelPreDeployWorkload: mv.GetWorkload()})
	if err != nil {
		return "", err
	}
	for _, c := range list {
		if c.Running() {
			return "its pre-deploy command still runs", nil
		}
	}
	if !gone {
		used, err := m.users(ctx, mv, true)
		if err != nil {
			return "", err
		}
		if len(used) > 0 {
			return "the files are still used by the container " + used[0], nil
		}
	}
	if m.Current() != ds {
		return "this server has just been told something new", nil
	}
	return "", nil
}

// halt is done once the service has stopped, so that it may start elsewhere.
func (m *Mover) halt(ctx context.Context, mv *agentv1.Move, _ func(func(*agentv1.MoveStatus))) error {
	return m.awaitStopped(ctx, mv, false, time.Now().Add(m.Patience))
}

// release is done once nothing of the service is left that could run. It
// never gives up: the service starts again on its old server after this.
func (m *Mover) release(ctx context.Context, mv *agentv1.Move, _ func(func(*agentv1.MoveStatus))) error {
	return m.awaitStopped(ctx, mv, true, time.Time{})
}

func (m *Mover) awaitStopped(ctx context.Context, mv *agentv1.Move, gone bool, deadline time.Time) error {
	said := ""
	for {
		why, err := m.inUse(ctx, mv, gone)
		if err == nil && why == "" {
			return nil
		}
		if err != nil {
			why = err.Error()
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return fmt.Errorf("the service did not stop: %s", why)
		}
		if why != said {
			m.Log.Info("move: waiting for the service to stop", "workload", mv.GetWorkload(), "reason", why)
			said = why
		}
		if err := sleep(ctx, min(time.Second, m.Interval)); err != nil {
			return err
		}
	}
}

// starts says when each container that has one of the volumes last started,
// helpers left out.
func (m *Mover) starts(ctx context.Context, mv *agentv1.Move) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range mv.GetVolumes() {
		list, err := m.Docker.ContainersWithVolume(ctx, v.GetVolume())
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			if _, ok := c.Labels[LabelHelper]; ok || out[c.ID] != "" {
				continue
			}
			d, err := m.Docker.InspectContainer(ctx, c.ID)
			if err != nil {
				return nil, err
			}
			out[c.ID] = "at " + d.State.StartedAt
		}
	}
	return out, nil
}

// mine reports whether a move made the volume for this service, and whether
// it was this very move.
func mine(v docker.Volume, mv *agentv1.Move) (service, move bool) {
	id, this, _ := strings.Cut(v.Labels[LabelMove], "/")
	service = id != "" && id == mv.GetServiceId()
	return service, service && this != "" && this == mv.GetId()
}

// cleanup removes a copy of a service's files that is no longer needed. It
// never touches a volume a container uses.
func (m *Mover) cleanup(ctx context.Context, mv *agentv1.Move, _ func(func(*agentv1.MoveStatus))) error {
	if err := checkVolumes(mv); err != nil {
		return err
	}
	if err := m.removeOldHelpers(ctx, mv.GetWorkload()); err != nil {
		return err
	}
	// The service's own container may still be on its way out.
	deadline := time.Now().Add(m.Patience)
	for {
		used, err := m.users(ctx, mv, false)
		if err != nil {
			return err
		}
		if len(used) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the old copy is still used by the container %s", used[0])
		}
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
	}
	if err := m.forgetCopy(mv); err != nil {
		return err
	}
	for _, v := range mv.GetVolumes() {
		vol, err := m.Docker.GetVolume(ctx, v.GetVolume())
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if _, this := mine(vol, mv); mv.GetOnlyMoved() && !this {
			continue
		}
		if err := m.Docker.RemoveVolume(ctx, v.GetVolume()); err != nil {
			return fmt.Errorf("delete the volume %s: %w", v.GetVolume(), err)
		}
		m.Log.Info("move: old copy deleted", "volume", v.GetVolume(), "workload", mv.GetWorkload())
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
