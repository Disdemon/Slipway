package controlplane

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/backup"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/reconcile"
	"github.com/Disdemon/Slipway/internal/seal"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

// memoryBucket is S3 enough for restic's repository: objects in memory, with
// ranges, HEAD and listing.
type memoryBucket struct {
	mu       sync.Mutex
	objects  map[string][]byte
	uploaded int
}

func (b *memoryBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/b"), "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		type object struct {
			Key  string
			Size int
		}
		var out struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []object
		}
		for k, v := range b.objects {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				out.Contents = append(out.Contents, object{k, len(v)})
			}
		}
		_ = xml.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b.objects[key] = body
		b.uploaded += len(body)
	case r.Method == http.MethodDelete:
		delete(b.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		v, ok := b.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(v))
	}
}

func (b *memoryBucket) keys(prefix string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for k := range b.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, strings.TrimPrefix(k, prefix))
		}
	}
	sort.Strings(out)
	return out
}

// noContainers is a Docker with nothing running.
type noContainers struct{}

func (noContainers) ListContainers(context.Context, map[string]string) ([]docker.Container, error) {
	return nil, nil
}
func (noContainers) Exec(context.Context, string, []string, []string, io.Writer, io.Writer) (int, error) {
	return 1, errors.New("no containers")
}
func (noContainers) CopyFile(context.Context, string, string, string, int64, io.Reader) error {
	return errors.New("no containers")
}
func (noContainers) StopContainer(context.Context, string, time.Duration) error { return nil }
func (noContainers) StartContainer(context.Context, string) error               { return nil }

// localRestic runs the real restic here, in a folder that has the volumes,
// against the agent's repository server on this computer.
type localRestic struct {
	bin, root string
	spec      backup.ResticSpec
	server    *httptest.Server
}

func (l *localRestic) Run(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	all := []string{"--repo", "rest:" + l.server.URL + "/repo/"}
	if l.spec.Cache != "" {
		all = append(all, "--cache-dir", l.spec.Cache)
	} else {
		all = append(all, "--no-cache")
	}
	cmd := exec.CommandContext(ctx, l.bin, append(all, args...)...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = l.root, stdout, stderr
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+l.spec.Password)
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

func (l *localRestic) Close() { l.server.Close() }

// buildRestic builds restic from tools/restic, the version the agent runs.
func buildRestic(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds restic")
	}
	var stderr bytes.Buffer
	// From its own folder, so that its go.mod picks the toolchain it needs.
	cmd := exec.Command("go", "tool", "-n", "restic")
	cmd.Dir, cmd.Stderr = "../../tools/restic", &stderr
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=auto")
	out, err := cmd.Output()
	if err != nil {
		report := t.Skipf
		// CI has the modules: there, this must not pass by being left out.
		if os.Getenv("SLIPWAY_DOCKER_TESTS") == "1" {
			report = t.Fatalf
		}
		report("restic cannot be built from tools/restic here (it needs its modules): %v\n%s", err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// resticHarness is slipd with a service that has two volumes on one node,
// and that node's backup runner.
type resticHarness struct {
	t       *testing.T
	project string
	cp      *ControlPlane
	agents  *agentService
	node    context.Context
	bucket  *memoryBucket
	runner  *backup.Runner
	root    string
	now     time.Time
	// infos are what each job was told.
	infos []*agentv1.ResticJobResponse
}

func newResticHarness(t *testing.T, project string) *resticHarness {
	h := &resticHarness{t: t, project: project, now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), root: t.TempDir(),
		bucket: &memoryBucket{objects: map[string][]byte{}}}
	h.cp = newControlPlane(t, func() time.Time { return h.now })
	h.agents = &agentService{cp: h.cp}
	ctx := context.Background()
	h.node = context.WithValue(ctx, nodeIDKey{}, "n1")
	srv := httptest.NewServer(h.bucket)
	t.Cleanup(srv.Close)
	h.must(h.cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: h.now,
		ExpiresAt: h.now.Add(time.Hour), UsesLeft: 1}))
	_, err := h.cp.store.EnrollNode(ctx, "tok", "s", h.now, state.Node{ID: "n1", EnrolledAt: h.now})
	h.must(err)
	h.must(h.cp.store.SetNodeRestic(ctx, "n1", true))
	_, err = h.cp.CreateProject(ctx, project)
	h.must(err)
	_, err = h.cp.PutService(ctx, project, "", workload.Spec{Name: "web", Image: "web:1",
		Volumes: []workload.Volume{{Name: "data", Path: "/data"}, {Name: "uploads", Path: "/uploads"}}}, state.ServiceOptions{})
	h.must(err)
	_, err = h.cp.SetBackupStorage(ctx, state.BackupStorage{Endpoint: srv.URL, Bucket: "b", Prefix: "slip", PathStyle: true,
		AccessKey: "AK", SecretKey: "SK"})
	h.must(err)
	// Not t.TempDir: in Docker the cache is written by root.
	dir, err := os.MkdirTemp("", "slipway-restic-")
	h.must(err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h.runner = &backup.Runner{
		Docker:  noContainers{},
		Changed: func() <-chan struct{} { return make(chan struct{}) },
		Restic: func(_ context.Context, req *agentv1.ResticJobRequest) (*agentv1.ResticJobResponse, error) {
			info, err := h.agents.ResticJob(h.node, req)
			if err == nil {
				h.infos = append(h.infos, info)
			}
			return info, err
		},
		Object: func(_ context.Context, req *agentv1.BackupObjectRequest) (*agentv1.BackupObjectResponse, error) {
			return h.agents.BackupObject(h.node, req)
		},
		ResticDir: dir,
		Log:       slog.New(slog.NewTextHandler(t.Output(), nil)),
		Pauses:    &reconcile.Pauses{},
	}
	return h
}

func (h *resticHarness) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *resticHarness) desired() *agentv1.DesiredState {
	ctx := context.Background()
	jobs, err := h.cp.store.ActiveBackups(ctx, "n1")
	h.must(err)
	_, services, err := h.cp.store.NodeServices(ctx, "n1")
	h.must(err)
	return &agentv1.DesiredState{Backups: backupJobs(jobs, services)}
}

// work runs the node's jobs, one at a time, and reports each to slipd.
func (h *resticHarness) work() {
	h.t.Helper()
	for {
		ds := h.desired()
		h.runner.Current = func() *agentv1.DesiredState { return ds }
		if !h.runner.Pass(context.Background()) {
			return
		}
		var done []*agentv1.BackupStatus
		for _, st := range h.runner.Statuses() {
			if st.GetState() != agentv1.BackupState_BACKUP_STATE_QUEUED {
				done = append(done, st)
			}
		}
		_, err := h.agents.ReportStatus(h.node, &agentv1.ReportStatusRequest{Backups: done})
		h.must(err)
		h.cp.statusWG.Wait()
	}
}

// backups lists the service's backups by number, and fails the test for one
// that did not succeed.
func (h *resticHarness) backups() map[int]state.Backup {
	h.t.Helper()
	list, err := h.cp.ListBackups(context.Background(), h.project, "", "web")
	h.must(err)
	out := map[int]state.Backup{}
	for _, b := range list {
		if b.Status != state.BackupSucceeded {
			h.t.Fatalf("backup #%d: %s %s", b.Number, b.Status, b.Message)
		}
		out[b.Number] = b
	}
	return out
}

func (h *resticHarness) write(path, content string) {
	h.t.Helper()
	p := filepath.Join(h.root, "volumes", filepath.FromSlash(path))
	h.must(os.MkdirAll(filepath.Dir(p), 0o700))
	h.must(os.WriteFile(p, []byte(content), 0o600))
}

func (h *resticHarness) read(path string) string {
	b, err := os.ReadFile(filepath.Join(h.root, "volumes", filepath.FromSlash(path)))
	if errors.Is(err, os.ErrNotExist) {
		return "(none)"
	}
	h.must(err)
	return string(b)
}

// dumpPipe is a download's stream, both ends.
type dumpPipe struct {
	grpc.ServerStream
	ctx  context.Context
	msgs chan *agentv1.SendDumpRequest
	done chan error
}

func (p *dumpPipe) Context() context.Context { return p.ctx }
func (p *dumpPipe) Recv() (*agentv1.SendDumpRequest, error) {
	m, ok := <-p.msgs
	if !ok {
		return nil, io.EOF
	}
	return m, nil
}
func (p *dumpPipe) SendAndClose(*agentv1.SendDumpResponse) error { return nil }

type dumpClient struct{ p *dumpPipe }

func (c dumpClient) Send(m *agentv1.SendDumpRequest) error { c.p.msgs <- m; return nil }
func (c dumpClient) CloseAndRecv() (*agentv1.SendDumpResponse, error) {
	close(c.p.msgs)
	return &agentv1.SendDumpResponse{}, <-c.p.done
}

// download streams a backup the way the API does, with the node answering.
func (h *resticHarness) download(number int) (string, []byte) {
	h.t.Helper()
	rs := h.cp.requests.attach("n1")
	defer h.cp.requests.detach("n1", rs)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	go func() {
		req := <-rs.out
		p := &dumpPipe{ctx: h.node, msgs: make(chan *agentv1.SendDumpRequest, 64), done: make(chan error, 1)}
		err := h.runner.Dump(ctx, req.GetDump(), func(context.Context) (backup.DumpSender, error) {
			go func() { p.done <- h.agents.SendDump(p) }()
			return dumpClient{p}, nil
		})
		rep := &agentv1.ReplyRequest{Id: req.GetId()}
		if err != nil {
			rep.Error = err.Error()
		}
		h.cp.requests.answer("n1", rep)
	}()
	var out bytes.Buffer
	var file string
	h.must(h.cp.StreamBackup(ctx, h.project, "", "web", number, func(name string) io.Writer {
		file = name
		return &out
	}))
	return file, out.Bytes()
}

// TestResticBackups runs the real restic through the agent's repository
// server and slipd's own handler, into a bucket in memory: a first backup, a
// second that sends little, retention, a restore, a stopped backup, a
// download, and a check of the bucket's objects as a repository of restic's
// own.
func TestResticBackups(t *testing.T) {
	bin := buildRestic(t)
	h := newResticHarness(t, "shop")
	ctx := context.Background()
	h.runner.OpenRestic = func(_ context.Context, spec backup.ResticSpec) (backup.ResticShell, error) {
		return &localRestic{bin: bin, root: h.root, spec: spec, server: httptest.NewServer(spec.Repository)}, nil
	}
	_, err := h.cp.SetVolumeBackup(ctx, h.project, "", "web", state.VolumeBackup{Schedule: "daily", Keep: 2})
	h.must(err)

	big := make([]byte, 3<<20)
	_, _ = rand.Read(big)
	h.write("data/big", string(big))
	h.write("data/sub/a.txt", "one")
	h.write("uploads/u", "up")

	scheduled := func() {
		t.Helper()
		h.now = h.now.Add(24 * time.Hour)
		h.must(h.cp.SweepBackups(ctx))
		h.work()
	}
	scheduled()
	first := h.backups()[1]
	if first.Format != state.FormatRestic || first.Snapshot == "" || first.Size != 3<<20+5 || first.Added < 3<<20 || !h.infos[0].GetCheck() {
		t.Fatalf("first %+v, check %v", first, h.infos[0].GetCheck())
	}
	repo := "slip/" + first.Key + "/"
	if !strings.HasPrefix(first.Key, "restic/svc_") || !slices.Contains(h.bucket.keys(repo), "config") {
		t.Fatalf("the repository is at %q: %v", repo, h.bucket.keys("slip/"))
	}

	h.write("data/sub/a.txt", "two")
	before := h.bucket.uploaded
	scheduled()
	second := h.backups()[2]
	if sent := h.bucket.uploaded - before; sent > 100<<10 || second.Added > 100<<10 || second.Size != first.Size || h.infos[1].GetCheck() {
		t.Fatalf("the second sent %d bytes: %+v, check %v", sent, second, h.infos[1].GetCheck())
	}

	// The third makes the first one too many: its snapshot and record go.
	h.write("data/sub/a.txt", "three")
	scheduled()
	list := h.backups()
	if len(list) != 2 || list[3].Snapshot == "" || list[3].Message != "" || h.infos[2].GetForget()[0] != first.Snapshot {
		t.Fatalf("after retention %+v", list)
	}
	if keys := h.bucket.keys(repo + "snapshots/"); len(keys) != 2 || slices.Contains(keys, first.Snapshot) {
		t.Fatalf("snapshots %v", keys)
	}

	// A week on, the repository is checked again.
	h.now = h.now.Add(7 * 24 * time.Hour)

	// A restore brings back what was changed and removed, and takes what was
	// added since.
	h.write("data/sub/a.txt", "broken")
	h.write("data/added", "later")
	// A folder of no volume in the backup is not the restore's to clean up.
	h.write("other/keep", "kept")
	h.must(os.Remove(filepath.Join(h.root, "volumes", "uploads", "u")))
	_, err = h.cp.Restore(ctx, h.project, "", "web", 2)
	h.must(err)
	h.work()
	h.backups()
	if a, added, u := h.read("data/sub/a.txt"), h.read("data/added"), h.read("uploads/u"); a != "two" || added != "(none)" || u != "up" {
		t.Fatalf("restored a=%q added=%q u=%q", a, added, u)
	}
	if h.read("other/keep") != "kept" {
		t.Fatal("the restore removed what is outside the backup's volumes")
	}
	h.must(os.RemoveAll(filepath.Join(h.root, "volumes", "other")))
	if h.read("data/big") != string(big) {
		t.Fatal("the big file changed")
	}

	// With the service stopped there are two passes, and one snapshot.
	_, err = h.cp.SetVolumeBackup(ctx, h.project, "", "web", state.VolumeBackup{Schedule: "daily", Keep: 2, Stop: true})
	h.must(err)
	had := len(h.bucket.keys(repo + "snapshots/"))
	_, err = h.cp.BackupNow(ctx, h.project, "", "web")
	h.must(err)
	h.work()
	if got := len(h.bucket.keys(repo + "snapshots/")); got != had+1 {
		t.Fatalf("%d snapshots after a stopped backup, had %d", got, had)
	}
	file, archive := h.download(2)
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	h.must(err)
	files := map[string]int64{}
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		h.must(err)
		files[strings.TrimPrefix(hdr.Name, "/")] = hdr.Size
	}
	if file != "web-backup-2.tar.gz" || files["data/sub/a.txt"] != 3 || files["data/big"] != 3<<20 || files["uploads/u"] != 2 {
		t.Fatalf("download %q: %v", file, files)
	}

	// The objects in the bucket are a repository restic opens by itself.
	local := t.TempDir()
	for _, k := range h.bucket.keys(repo) {
		p := filepath.Join(local, filepath.FromSlash(k))
		h.must(os.MkdirAll(filepath.Dir(p), 0o700))
		h.must(os.WriteFile(p, h.bucket.objects[repo+k], 0o600))
	}
	views, err := h.cp.BackupRepositories(ctx)
	h.must(err)
	if len(views) != 1 || !strings.HasPrefix(views[0].Address, "s3:http") || !strings.HasSuffix(views[0].Address, "/b/"+strings.TrimSuffix(repo, "/")) {
		t.Fatalf("repositories %+v", views)
	}
	password, err := h.cp.BackupRepositoryPassword(ctx, views[0].ServiceID)
	h.must(err)
	cmd := exec.Command(bin, "-r", local, "--no-cache", "check", "--read-data")
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+password)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restic check of the objects: %v\n%s", err, out)
	}

	// The repository and its password outlive the service, as its objects do.
	objects := len(h.bucket.keys(repo))
	h.must(h.cp.DeleteService(ctx, h.project, "", "web"))
	if got, err := h.cp.BackupRepositoryPassword(ctx, views[0].ServiceID); err != nil || got != password || len(h.bucket.keys(repo)) != objects {
		t.Fatalf("after deleting the service: %v", err)
	}
}

func TestBackupObjectRefused(t *testing.T) {
	h := newResticHarness(t, "shop")
	ctx := context.Background()
	b, err := h.cp.BackupNow(ctx, h.project, "", "web")
	h.must(err)
	if b.Format != state.FormatRestic {
		t.Fatalf("%+v", b)
	}
	name := strings.Repeat("ab", 32)
	ask := func(node string, op agentv1.ObjectOp, typ, object string) error {
		_, err := h.agents.BackupObject(context.WithValue(ctx, nodeIDKey{}, node), &agentv1.BackupObjectRequest{
			Workload: "shop-web", Number: uint64(b.Number), Op: op, Type: typ, Name: object})
		return err
	}
	const (
		get    = agentv1.ObjectOp_OBJECT_OP_GET
		put    = agentv1.ObjectOp_OBJECT_OP_PUT
		list   = agentv1.ObjectOp_OBJECT_OP_LIST
		remove = agentv1.ObjectOp_OBJECT_OP_DELETE
	)
	refused := func(what string, err error, code codes.Code) {
		t.Helper()
		if status.Code(err) != code {
			t.Errorf("%s: %v", what, err)
		}
	}
	// Names that would leave the repository, or are not restic's.
	for _, bad := range []string{"", "..", "../config", "a/b", name + "/x", "../../other/data/ab/" + name,
		strings.ToUpper(name), name[:63], name + "0"} {
		refused("data "+bad, ask("n1", get, "data", bad), codes.InvalidArgument)
	}
	for _, bad := range []string{"", "..", "data/../..", "restic", "Data"} {
		refused("type "+bad, ask("n1", get, bad, name), codes.InvalidArgument)
	}
	refused("config with a name", ask("n1", get, "config", name), codes.InvalidArgument)
	refused("list of config", ask("n1", list, "config", ""), codes.InvalidArgument)

	// The URL is for one object, in this service's repository.
	resp, err := h.agents.BackupObject(h.node, &agentv1.BackupObjectRequest{Workload: "shop-web", Number: uint64(b.Number), Op: put, Type: "data", Name: name})
	h.must(err)
	if !strings.Contains(resp.GetUrl(), "/b/slip/"+b.Key+"/data/ab/"+name+"?") || !strings.Contains(resp.GetUrl(), "X-Amz-Expires=900") {
		t.Fatalf("url %s", resp.GetUrl())
	}

	// What is there is never written over.
	h.bucket.objects["slip/"+b.Key+"/data/ab/"+name] = []byte("x")
	resp, err = h.agents.BackupObject(h.node, &agentv1.BackupObjectRequest{Workload: "shop-web", Number: uint64(b.Number), Op: put, Type: "data", Name: name})
	if h.must(err); resp.GetUrl() != "" || !resp.GetExists() || resp.GetSize() != 1 {
		t.Fatalf("overwrite: %v", resp)
	}

	// Without snapshots to forget, only locks go.
	for _, typ := range []string{"data", "index", "snapshots", "keys"} {
		refused("delete "+typ, ask("n1", remove, typ, name), codes.PermissionDenied)
	}
	refused("delete config", ask("n1", remove, "config", ""), codes.PermissionDenied)
	h.must(ask("n1", remove, "locks", name))

	// Another node, another service's job, and a download nobody asked for.
	refused("another node", ask("n2", get, "data", name), codes.NotFound)
	_, err = h.agents.BackupObject(h.node, &agentv1.BackupObjectRequest{Workload: "shop-other", Number: 1, Op: get, Type: "data", Name: name})
	refused("another service", err, codes.NotFound)
	_, err = h.agents.BackupObject(h.node, &agentv1.BackupObjectRequest{Session: "made-up", Op: get, Type: "data", Name: name})
	refused("a made-up download", err, codes.NotFound)
	_, err = h.agents.ResticJob(context.WithValue(ctx, nodeIDKey{}, "n2"), &agentv1.ResticJobRequest{Workload: "shop-web", Number: uint64(b.Number)})
	refused("another node's password", err, codes.NotFound)
	_, err = h.agents.GetBackupURL(h.node, &agentv1.GetBackupURLRequest{Workload: "shop-web", Number: uint64(b.Number)})
	refused("an archive URL for a restic backup", err, codes.FailedPrecondition)

	// A finished job opens nothing.
	_, err = h.agents.ReportStatus(h.node, &agentv1.ReportStatusRequest{Backups: []*agentv1.BackupStatus{
		{Workload: "shop-web", Number: uint64(b.Number), State: agentv1.BackupState_BACKUP_STATE_SUCCEEDED, Snapshot: name}}})
	h.must(err)
	refused("a finished job", ask("n1", get, "data", name), codes.NotFound)
	_, err = h.agents.ResticJob(h.node, &agentv1.ResticJobRequest{Workload: "shop-web", Number: uint64(b.Number)})
	refused("a finished job's password", err, codes.NotFound)

	// A restore reads, and locks; it writes and removes nothing else.
	r, err := h.cp.Restore(ctx, h.project, "", "web", b.Number)
	h.must(err)
	b.Number = r.Number
	h.must(ask("n1", get, "data", name))
	h.must(ask("n1", put, "locks", name))
	refused("a restore's upload", ask("n1", put, "data", name), codes.PermissionDenied)
	refused("a restore's upload of a snapshot", ask("n1", put, "snapshots", name), codes.PermissionDenied)
	refused("a restore's delete", ask("n1", remove, "snapshots", name), codes.PermissionDenied)

	// An older agent keeps making whole archives.
	h.must(h.cp.store.SetNodeRestic(ctx, "n1", false))
	_, err = h.cp.Restore(ctx, h.project, "", "web", 1)
	if err == nil {
		t.Fatal("an older agent was given a restic restore")
	}
}

// TestRepositoryPasswordKept proves that slipd backs itself up once a new
// repository holds a backup, as its password is nowhere else, and only then.
func TestRepositoryPasswordKept(t *testing.T) {
	h := newResticHarness(t, "shop")
	ctx := context.Background()
	master, err := seal.NewKey()
	h.must(err)
	h.cp.cpBackups.cfg.Source.MasterKeyFile = filepath.Join(t.TempDir(), "master.key")
	h.must(seal.WriteFile(h.cp.cpBackups.cfg.Source.MasterKeyFile, master))
	h.cp.cpBackups.cfg.Source.Run = func(_ context.Context, _ []string, _ string, args ...string) error {
		return os.WriteFile(filepath.Join(strings.TrimSuffix(args[7], ":/backup"), "slipd.dump"), []byte("db"), 0o600)
	}
	last := func() *state.ControlPlaneBackupRun {
		waitFor(t, func() bool { v, _ := h.cp.ControlPlaneBackup(ctx); return v.LastRun != nil && v.Running == "" })
		v, err := h.cp.ControlPlaneBackup(ctx)
		h.must(err)
		return v.LastRun
	}
	backUp := func() state.Backup {
		t.Helper()
		h.now = h.now.Add(time.Minute)
		b, err := h.cp.BackupNow(ctx, h.project, "", "web")
		h.must(err)
		h.now = h.now.Add(time.Minute)
		_, err = h.agents.ReportStatus(h.node, &agentv1.ReportStatusRequest{Backups: []*agentv1.BackupStatus{{Workload: "shop-web",
			Number: uint64(b.Number), State: agentv1.BackupState_BACKUP_STATE_SUCCEEDED, Snapshot: strings.Repeat("ab", 32)}}})
		h.must(err)
		return b
	}
	_, err = h.cp.EnableControlPlaneBackup(ctx, "me")
	h.must(err)
	if run := last(); !run.OK || run.Trigger != CPBackupManual {
		t.Fatalf("turning it on: %+v", run)
	}
	first := backUp()
	waitFor(t, func() bool {
		v, _ := h.cp.ControlPlaneBackup(ctx)
		return v.LastRun.Trigger == CPBackupRepository && v.Running == ""
	})
	run := last()
	if !run.OK {
		t.Fatalf("a new repository: %+v", run)
	}
	if second := backUp(); second.Key != first.Key {
		t.Fatalf("the repository moved from %s to %s", first.Key, second.Key)
	}
	if again := last(); !again.StartedAt.Equal(run.StartedAt) {
		t.Fatalf("slipd was backed up again for a password it had kept: %+v", again)
	}
}
