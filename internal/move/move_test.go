package move

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/pki"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

type file struct {
	body string
	mode int64
	uid  int
}

// fakeDocker keeps volumes in memory.
type fakeDocker struct {
	mu         sync.Mutex
	volumes    map[string]map[string]file
	labels     map[string]map[string]string
	containers map[string]docker.Container
	mounts     map[string][]docker.Mount
	n          int
	// spoil changes what is written, and slow holds up reading.
	spoil func(name, body string) string
	slow  func()
	// during runs while files are read; started is when containers started.
	during  func()
	started map[string]string
	// created counts how often a volume was made.
	created int
}

func newDocker() *fakeDocker {
	return &fakeDocker{volumes: map[string]map[string]file{}, labels: map[string]map[string]string{},
		containers: map[string]docker.Container{}, mounts: map[string][]docker.Mount{}}
}

func (f *fakeDocker) ListContainers(_ context.Context, labels map[string]string) ([]docker.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []docker.Container
	for _, c := range f.containers {
		ok := true
		for k, v := range labels {
			ok = ok && c.Labels[k] == v
		}
		if ok {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeDocker) ContainersWithVolume(_ context.Context, name string) ([]docker.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []docker.Container
	for id, c := range f.containers {
		if slices.ContainsFunc(f.mounts[id], func(m docker.Mount) bool { return m.Source == name }) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeDocker) ImageExists(context.Context, string) (bool, error) { return true, nil }
func (f *fakeDocker) PullImage(context.Context, string) error           { return nil }
func (f *fakeDocker) StartContainer(context.Context, string) error      { return nil }
func (f *fakeDocker) WaitContainer(context.Context, string) (int, error) {
	return 0, nil
}

func (f *fakeDocker) CreateContainer(_ context.Context, name string, cfg docker.ContainerConfig) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	id := fmt.Sprintf("c%d", f.n)
	f.containers[id] = docker.Container{ID: id, Names: []string{"/" + name}, Labels: cfg.Labels, State: "created"}
	f.mounts[id] = cfg.HostConfig.Mounts
	for _, m := range cfg.HostConfig.Mounts {
		if f.volumes[m.Source] == nil {
			f.volumes[m.Source] = map[string]file{}
		}
	}
	return id, nil
}

func (f *fakeDocker) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.containers, id)
	delete(f.mounts, id)
	return nil
}

func (f *fakeDocker) InspectContainer(_ context.Context, id string) (docker.ContainerDetails, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := docker.ContainerDetails{ID: id}
	d.State.StartedAt = f.started[id]
	return d, nil
}

// app puts a container of the service there, in a state.
func (f *fakeDocker) app(state, started string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers["app"] = docker.Container{ID: "app", Names: []string{"/shop-db"}, State: state,
		Labels: map[string]string{reconcile.LabelNode: "node_old", reconcile.LabelWorkload: "shop-db"}}
	f.mounts["app"] = []docker.Mount{{Source: "dokforge_shop-data"}}
	f.started = map[string]string{"app": started}
}

func (f *fakeDocker) Logs(_ context.Context, id string, _ docker.LogOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.mounts[id] {
		for _, x := range f.volumes[m.Source] {
			n += len(x.body)
		}
	}
	return fmt.Sprintf("2026-12-22T10:00:00Z %d\t/volumes\n", (n+1023)/1024), nil
}

func (f *fakeDocker) GetVolume(_ context.Context, name string) (docker.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.volumes[name]; !ok {
		return docker.Volume{}, docker.ErrNotFound
	}
	return docker.Volume{Name: name, Labels: f.labels[name]}, nil
}

func (f *fakeDocker) CreateVolume(_ context.Context, name string, labels map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes[name], f.labels[name] = map[string]file{}, labels
	f.created++
	return nil
}

func (f *fakeDocker) RemoveVolume(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.volumes, name)
	delete(f.labels, name)
	return nil
}

func (f *fakeDocker) ArchiveFrom(ctx context.Context, id, _ string) (io.ReadCloser, error) {
	f.mu.Lock()
	during := f.during
	f.during = nil
	f.mu.Unlock()
	if during != nil {
		defer during() // once the files are read, and the lock is free
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.slow != nil {
		pr, _ := io.Pipe()
		context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })
		f.slow()
		return pr, nil
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "volumes/", Typeflag: tar.TypeDir, Mode: 0o755})
	for _, m := range f.mounts[id] {
		dir := strings.TrimPrefix(m.Target, "/") + "/"
		_ = tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755})
		for _, name := range slices.Sorted(maps.Keys(f.volumes[m.Source])) {
			x := f.volumes[m.Source][name]
			_ = tw.WriteHeader(&tar.Header{Name: dir + name, Typeflag: tar.TypeReg, Mode: x.mode, Uid: x.uid, Uname: "app", Size: int64(len(x.body))})
			_, _ = io.WriteString(tw, x.body)
		}
	}
	_ = tw.Close()
	return io.NopCloser(&buf), nil
}

func (f *fakeDocker) ExtractTo(_ context.Context, id, _ string, r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		vol, name, _ := strings.Cut(h.Name, "/")
		if h.Typeflag != tar.TypeReg {
			continue
		}
		f.mu.Lock()
		for _, m := range f.mounts[id] {
			if m.Target == "/volumes/"+vol {
				s := string(body)
				if f.spoil != nil {
					s = f.spoil(name, s)
				}
				f.volumes[m.Source][name] = file{body: s, mode: h.Mode, uid: h.Uid}
			}
		}
		f.mu.Unlock()
	}
}

// node is one side of a move, with its desired state.
type node struct {
	*Mover
	docker *fakeDocker
	mu     sync.Mutex
	ds     *agentv1.DesiredState
	ch     chan struct{}
	status []*agentv1.MoveStatus
}

func (n *node) set(moves ...*agentv1.Move) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.ds = &agentv1.DesiredState{Mesh: &agentv1.Mesh{NodeAddress: "10.240.0.1"}, Moves: moves}
	close(n.ch)
	n.ch = make(chan struct{})
}

func (n *node) wait(t *testing.T, want agentv1.MoveState) *agentv1.MoveStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		n.mu.Lock()
		for _, st := range n.status {
			if st.GetState() == want {
				n.mu.Unlock()
				return st
			}
		}
		last := n.status
		n.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatalf("never %v; last %v", want, last)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// pair makes two nodes of one cluster that reach each other over loopback.
func pair(t *testing.T) (from, to *node) {
	t.Helper()
	ca, err := pki.NewCA(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	real := ""
	mk := func(id string) *node {
		key, csr, err := pki.NewNodeKey()
		if err != nil {
			t.Fatal(err)
		}
		cert, err := ca.SignNodeCSR(csr, id, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		keyPEM, err := pki.EncodePrivateKeyPEM(key)
		if err != nil {
			t.Fatal(err)
		}
		n := &node{docker: newDocker(), ds: &agentv1.DesiredState{}, ch: make(chan struct{})}
		n.Mover = &Mover{
			Docker: n.docker, NodeID: id, Dir: t.TempDir(),
			Current: func() *agentv1.DesiredState { n.mu.Lock(); defer n.mu.Unlock(); return n.ds },
			Changed: func() <-chan struct{} { n.mu.Lock(); defer n.mu.Unlock(); return n.ch },
			TLSFiles: func() ([]byte, []byte, []byte, error) {
				return pki.EncodeCertPEM(ca.Cert), pki.EncodeCertPEM(cert), keyPEM, nil
			},
			OnStatus: func(s []*agentv1.MoveStatus) { n.mu.Lock(); n.status = s; n.mu.Unlock() },
			Interval: 10 * time.Millisecond, Patience: 5 * time.Second, Stall: 5 * time.Second,
			listen: func(string) (net.Listener, error) {
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err == nil {
					mu.Lock()
					real = l.Addr().String()
					mu.Unlock()
				}
				return l, err
			},
			dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				mu.Lock()
				a := real
				mu.Unlock()
				return (&net.Dialer{}).DialContext(ctx, network, a)
			},
		}
		return n
	}
	return mk("node_old"), mk("node_new")
}

func run(t *testing.T, n *node) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); n.Run(ctx) }()
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
		}
	}
	t.Cleanup(stop)
	return stop
}

var vols = []*agentv1.BackupVolume{{Name: "shop-data", Volume: "dokforge_shop-data"}, {Name: "shop-up", Volume: "dokforge_shop-up"}}

func step(s agentv1.MoveStep, peer string) *agentv1.Move {
	return &agentv1.Move{Workload: "shop-db", Number: 2, Id: "mov_b", Step: s, Volumes: vols, ServiceId: "svc_1", Peer: peer, Address: "10.240.0.1:5444"}
}

func send() *agentv1.Move    { return step(agentv1.MoveStep_MOVE_STEP_SEND, "node_new") }
func receive() *agentv1.Move { return step(agentv1.MoveStep_MOVE_STEP_RECEIVE, "node_old") }

func fill(n *node) {
	n.docker.volumes["dokforge_shop-data"] = map[string]file{"PG_VERSION": {"17", 0o600, 999}, "base": {strings.Repeat("rows", 50_000), 0o600, 999}}
	n.docker.volumes["dokforge_shop-up"] = map[string]file{"a.png": {"png", 0o644, 33}}
}

func same(t *testing.T, from, to *node) {
	t.Helper()
	for _, v := range vols {
		if !maps.Equal(from.docker.volumes[v.Volume], to.docker.volumes[v.Volume]) {
			t.Fatalf("volume %s is not the same", v.Volume)
		}
	}
}

func TestMoveFiles(t *testing.T) {
	from, to := pair(t)
	fill(from)
	want := maps.Clone(from.docker.volumes["dokforge_shop-data"])
	run(t, from)
	run(t, to)

	from.set(step(agentv1.MoveStep_MOVE_STEP_MEASURE, "node_new"))
	image := ""
	to.Image = func(_ context.Context, ref, _ string) error { image = ref; return nil }
	prep := step(agentv1.MoveStep_MOVE_STEP_PREPARE, "node_old")
	prep.Image = "postgres:17"
	to.set(prep)
	if st := to.wait(t, agentv1.MoveState_MOVE_STATE_DONE); st.GetTotalBytes() < 200_000 {
		t.Fatalf("size %d", st.GetTotalBytes())
	}
	if image != "postgres:17" {
		t.Fatalf("image %q", image)
	}
	if to.docker.created != 0 {
		t.Fatal("preparing made volumes")
	}

	// The service has not quite stopped yet: the new node waits.
	from.docker.mu.Lock()
	from.docker.containers["app"] = docker.Container{ID: "app", Names: []string{"/shop-db"}, State: "running"}
	from.docker.mounts["app"] = []docker.Mount{{Source: "dokforge_shop-data"}}
	from.docker.mu.Unlock()
	from.set(send())
	to.set(receive())
	time.Sleep(100 * time.Millisecond)
	to.docker.mu.Lock()
	early := len(to.docker.volumes["dokforge_shop-data"])
	to.docker.mu.Unlock()
	if early != 0 {
		t.Fatal("copied while the service ran")
	}
	from.docker.mu.Lock()
	c := from.docker.containers["app"]
	c.State = "exited"
	from.docker.containers["app"] = c
	from.docker.mu.Unlock()

	st := to.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
	if st.GetFiles() != 3 || st.GetBytes() != 200_005 {
		t.Fatalf("status %v", st)
	}
	same(t, from, to)
	if !maps.Equal(want, from.docker.volumes["dokforge_shop-data"]) {
		t.Fatal("the original changed")
	}
	if got := to.docker.labels["dokforge_shop-data"][LabelMove]; got != "svc_1/mov_b" {
		t.Fatalf("label %q", got)
	}
	for _, n := range []*node{from, to} {
		if left, _ := n.docker.ListContainers(context.Background(), map[string]string{LabelHelper: "shop-db"}); len(left) != 0 {
			t.Fatalf("helpers left: %v", left)
		}
	}
}

// An agent that restarts after a finished copy must not make it again: the
// service may be starting on it.
func TestFinishedCopyIsNotMadeAgain(t *testing.T) {
	from, to := pair(t)
	fill(from)
	run(t, from)
	stop := run(t, to)
	from.set(send())
	to.set(receive())
	to.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
	stop()
	made := to.docker.created
	to.docker.volumes["dokforge_shop-up"]["new.png"] = file{"written since", 0o644, 33}

	again := &node{docker: to.docker, ds: to.ds, ch: make(chan struct{})}
	again.Mover = &Mover{Docker: to.docker, NodeID: "node_new", Dir: to.Dir, TLSFiles: to.TLSFiles, dial: to.dial, listen: to.listen,
		Current: func() *agentv1.DesiredState { again.mu.Lock(); defer again.mu.Unlock(); return again.ds },
		Changed: func() <-chan struct{} { return again.ch }, Interval: 10 * time.Millisecond,
		OnStatus: func(s []*agentv1.MoveStatus) { again.mu.Lock(); again.status = s; again.mu.Unlock() }}
	run(t, again)
	if st := again.wait(t, agentv1.MoveState_MOVE_STATE_DONE); st.GetFiles() != 3 {
		t.Fatalf("status %v", st)
	}
	if to.docker.created != made || to.docker.volumes["dokforge_shop-up"]["new.png"].body == "" {
		t.Fatal("the copy was made again")
	}
}

func TestMoveRefusals(t *testing.T) {
	fails := func(t *testing.T, to *node, mv *agentv1.Move, want string) {
		t.Helper()
		run(t, to)
		to.set(mv)
		if st := to.wait(t, agentv1.MoveState_MOVE_STATE_FAILED); !strings.Contains(st.GetMessage(), want) {
			t.Fatalf("message %q, want %q", st.GetMessage(), want)
		}
	}
	t.Run("other files in the way", func(t *testing.T) {
		_, to := pair(t)
		to.docker.volumes["dokforge_shop-data"] = map[string]file{"mine": {"keep", 0o600, 0}}
		fails(t, to, step(agentv1.MoveStep_MOVE_STEP_PREPARE, "node_old"), "already a volume dokforge_shop-data")
		if to.docker.volumes["dokforge_shop-data"]["mine"].body != "keep" {
			t.Fatal("other files were deleted")
		}
	})
	t.Run("files of this service that dokd does not know of", func(t *testing.T) {
		_, to := pair(t)
		to.docker.volumes["dokforge_shop-data"] = map[string]file{"mine": {"keep", 0o600, 0}}
		to.docker.labels["dokforge_shop-data"] = map[string]string{LabelMove: "svc_1/mov_a"}
		fails(t, to, step(agentv1.MoveStep_MOVE_STEP_PREPARE, "node_old"), "already a volume dokforge_shop-data")
	})
	t.Run("other files when the copy begins", func(t *testing.T) {
		from, to := pair(t)
		fill(from)
		run(t, from)
		from.set(send())
		to.docker.volumes["dokforge_shop-data"] = map[string]file{"mine": {"keep", 0o600, 0}}
		fails(t, to, receive(), "already a volume dokforge_shop-data")
		if to.docker.volumes["dokforge_shop-data"]["mine"].body != "keep" {
			t.Fatal("other files were deleted")
		}
	})
	t.Run("disk full", func(t *testing.T) {
		from, to := pair(t)
		fill(from)
		run(t, from)
		from.set(step(agentv1.MoveStep_MOVE_STEP_MEASURE, "node_new"))
		to.Free = func() uint64 { return 1 << 20 }
		fails(t, to, step(agentv1.MoveStep_MOVE_STEP_PREPARE, "node_old"), "not enough room")
	})
	t.Run("a node the move is not for", func(t *testing.T) {
		from, to := pair(t)
		fill(from)
		run(t, from)
		mv := send()
		mv.Peer = "node_third"
		from.set(mv)
		to.Patience = 100 * time.Millisecond
		fails(t, to, receive(), "no such move")
	})
	t.Run("not the node it should be", func(t *testing.T) {
		from, to := pair(t)
		fill(from)
		run(t, from)
		from.set(send())
		to.Patience = 100 * time.Millisecond
		fails(t, to, step(agentv1.MoveStep_MOVE_STEP_RECEIVE, "node_third"), "not node_third")
	})
	t.Run("damaged on the way", func(t *testing.T) {
		from, to := pair(t)
		fill(from)
		run(t, from)
		from.set(send())
		to.docker.spoil = func(name, body string) string { return strings.Replace(body, "png", "gif", 1) }
		fails(t, to, receive(), "not the same as the original")
	})
	t.Run("nothing arrives", func(t *testing.T) {
		from, to := pair(t)
		fill(from)
		from.docker.slow = func() {}
		run(t, from)
		from.set(send())
		to.Stall = 40 * time.Millisecond
		fails(t, to, receive(), "nothing arrived")
	})
}

// Files that something wrote to while they were read are not a copy, although
// both sides have the same bytes.
func TestServiceRanDuringTheCopy(t *testing.T) {
	from, to := pair(t)
	fill(from)
	from.docker.app("exited", "10:00")
	from.docker.during = func() {
		from.docker.app("exited", "10:05") // it started, wrote, and stopped
		from.docker.mu.Lock()
		from.docker.volumes["dokforge_shop-up"]["b.png"] = file{"late", 0o644, 33}
		from.docker.mu.Unlock()
	}
	run(t, from)
	from.set(send())
	run(t, to)
	to.set(receive())
	to.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
	if to.docker.created != 4 {
		t.Fatalf("%d volumes made: the copy was not made again", to.docker.created)
	}
	same(t, from, to)
}

// The files are not handed out, and the service does not start elsewhere,
// while this server may still be starting it.
func TestNotQuiet(t *testing.T) {
	from, to := pair(t)
	fill(from)
	var quiet atomic.Bool
	from.Quiet = func(ds *agentv1.DesiredState, name string) bool {
		return quiet.Load() && ds == from.Current() && name == "shop-db"
	}
	run(t, from)
	run(t, to)
	from.set(send())
	to.set(receive())
	time.Sleep(100 * time.Millisecond)
	to.docker.mu.Lock()
	early := len(to.docker.volumes["dokforge_shop-data"])
	to.docker.mu.Unlock()
	if early != 0 || from.done() {
		t.Fatal("went on while the server was still at work on the service")
	}
	quiet.Store(true)
	from.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
	to.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
}

func (n *node) done() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.ContainsFunc(n.status, func(s *agentv1.MoveStatus) bool { return s.GetState() == agentv1.MoveState_MOVE_STATE_DONE })
}

func TestRelease(t *testing.T) {
	n, _ := pair(t)
	n.Patience = time.Millisecond // it does not give up all the same
	n.docker.app("running", "10:00")
	mv := step(agentv1.MoveStep_MOVE_STEP_RELEASE, "")
	run(t, n)
	still := func(why string) {
		t.Helper()
		time.Sleep(60 * time.Millisecond)
		if n.done() {
			t.Fatal("released although " + why)
		}
	}
	n.mu.Lock()
	n.ds = &agentv1.DesiredState{Moves: []*agentv1.Move{mv}, Workloads: []*agentv1.Workload{{Name: "shop-db", Stopped: "soon"}}}
	close(n.ch)
	n.ch = make(chan struct{})
	n.mu.Unlock()
	n.docker.mu.Lock()
	delete(n.docker.containers, "app")
	n.docker.mu.Unlock()
	still("the desired state has the service")
	n.docker.app("exited", "10:00")
	n.set(mv)
	still("a container is left that Docker may start again")
	_ = n.docker.RemoveContainer(context.Background(), "app")
	n.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
}

// After dokd was restored from a backup, a move may have the number of an
// earlier one, whose copy is not the one that is asked for.
func TestCopyOfAnotherMoveDoesNotCount(t *testing.T) {
	for name, spoil := range map[string]func(to *node){
		"another move": func(to *node) {
			_ = to.rememberCopy(&agentv1.Move{Workload: "shop-db", Number: 2, ServiceId: "svc_1", Id: "mov_a"}, 9, 9)
		},
		"the volumes are gone": func(to *node) { _ = to.rememberCopy(receive(), 9, 9) },
	} {
		t.Run(name, func(t *testing.T) {
			from, to := pair(t)
			fill(from)
			spoil(to)
			run(t, from)
			run(t, to)
			from.set(send())
			to.set(receive())
			if st := to.wait(t, agentv1.MoveState_MOVE_STATE_DONE); st.GetFiles() != 3 {
				t.Fatalf("status %v", st)
			}
			same(t, from, to)
		})
	}
}

// A service that starts on files this node has gets them as they are.
func TestUseCopy(t *testing.T) {
	_, to := pair(t)
	to.docker.volumes["dokforge_shop-data"] = map[string]file{"mine": {"keep", 0o600, 0}}
	run(t, to)
	mv := step(agentv1.MoveStep_MOVE_STEP_PREPARE, "node_old")
	mv.UseCopy = true
	to.set(mv)
	if st := to.wait(t, agentv1.MoveState_MOVE_STATE_FAILED); !strings.Contains(st.GetMessage(), "dokforge_shop-up is no longer there") {
		t.Fatalf("message %q", st.GetMessage())
	}
	to.docker.mu.Lock()
	to.docker.volumes["dokforge_shop-up"] = map[string]file{}
	to.docker.mu.Unlock()
	mv = receive()
	mv.UseCopy = true
	to.set(mv)
	to.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
	if to.docker.created != 0 || to.docker.volumes["dokforge_shop-data"]["mine"].body != "keep" {
		t.Fatal("the files that were there changed")
	}
}

// A server that is at work on another service when the copy ends has the
// other side wait, for longer than it would for a copy that broke off.
func TestBusyWhenTheCopyEnds(t *testing.T) {
	from, to := pair(t)
	fill(from)
	var busy atomic.Bool
	from.Quiet = func(*agentv1.DesiredState, string) bool { return !busy.Load() }
	from.docker.during = func() {
		busy.Store(true)
		time.AfterFunc(400*time.Millisecond, func() { busy.Store(false) })
	}
	from.Stall, to.Stall = 150*time.Millisecond, 150*time.Millisecond
	run(t, from)
	from.set(send())
	run(t, to)
	to.set(receive())
	to.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
	if to.docker.created != 2 {
		t.Fatalf("%d volumes made: the copy was made again", to.docker.created)
	}
	same(t, from, to)
}

// Only the volumes that are known to be an older copy are replaced.
func TestReplacesOnlyTheOlderCopy(t *testing.T) {
	_, to := pair(t)
	to.docker.volumes["dokforge_shop-up"] = map[string]file{"mine": {"keep", 0o600, 0}}
	run(t, to)
	mv := step(agentv1.MoveStep_MOVE_STEP_PREPARE, "node_old")
	mv.Replace = []string{"dokforge_shop-data"}
	to.set(mv)
	if st := to.wait(t, agentv1.MoveState_MOVE_STATE_FAILED); !strings.Contains(st.GetMessage(), "already a volume dokforge_shop-up") {
		t.Fatalf("message %q", st.GetMessage())
	}
}

func TestReplaceOlderCopy(t *testing.T) {
	from, to := pair(t)
	fill(from)
	to.docker.volumes["dokforge_shop-data"] = map[string]file{"stale": {"old", 0o600, 999}}
	run(t, from)
	run(t, to)
	from.set(send())
	mv := receive()
	mv.Replace = []string{"dokforge_shop-data"}
	to.set(mv)
	to.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
	same(t, from, to)
}

func TestCleanup(t *testing.T) {
	_, n := pair(t)
	n.docker.volumes = map[string]map[string]file{"dokforge_shop-data": {}, "dokforge_shop-up": {}, "other": {}}
	n.docker.labels["dokforge_shop-data"] = map[string]string{LabelMove: "svc_1/mov_b"}
	n.docker.labels["dokforge_shop-up"] = map[string]string{LabelMove: "svc_1/mov_a"}
	if err := n.rememberCopy(receive(), 1, 1); err != nil {
		t.Fatal(err)
	}
	run(t, n)
	mv := step(agentv1.MoveStep_MOVE_STEP_CLEANUP, "")
	mv.OnlyMoved = true
	n.set(mv)
	n.wait(t, agentv1.MoveState_MOVE_STATE_DONE)
	if got := slices.Sorted(maps.Keys(n.docker.volumes)); !slices.Equal(got, []string{"dokforge_shop-up", "other"}) {
		t.Fatalf("volumes %v", got)
	}
	if _, err := os.Stat(n.finishedFile("shop-db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("still remembers the copy it deleted: %v", err)
	}

	// A volume in use stays.
	n.Patience = 50 * time.Millisecond
	n.docker.mu.Lock()
	n.docker.containers["app"] = docker.Container{ID: "app", Names: []string{"/shop-db"}, State: "exited"}
	n.docker.mounts["app"] = []docker.Mount{{Source: "dokforge_shop-up"}}
	n.docker.mu.Unlock()
	mv = step(agentv1.MoveStep_MOVE_STEP_CLEANUP, "")
	mv.Id = "mov_c"
	n.set(mv)
	if st := n.wait(t, agentv1.MoveState_MOVE_STATE_FAILED); !strings.Contains(st.GetMessage(), "still used by the container") {
		t.Fatalf("message %q", st.GetMessage())
	}
}
