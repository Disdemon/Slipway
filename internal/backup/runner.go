// Package backup runs the backups and restores in a node's desired state:
// it dumps a database inside its container, or copies the files in a
// service's volumes, and uploads that to a presigned URL, or downloads one
// and loads it. Volumes go into a restic repository where the agent can
// (docs/adr/0090-restic-volume-backups.md). The node never holds the
// storage's keys. See docs/adr/0012-databases.md and
// docs/adr/0037-volume-backups.md.
package backup

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
	"github.com/Disdemon/DokForge/internal/s3"
)

// Docker is what the runner needs from the Docker daemon. *docker.Client
// implements it.
type Docker interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	Exec(ctx context.Context, containerID string, cmd, env []string, stdout, stderr io.Writer) (int, error)
	CopyFile(ctx context.Context, containerID, dir, name string, size int64, r io.Reader) error
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	StartContainer(ctx context.Context, id string) error
}

// Runner runs backups one at a time.
type Runner struct {
	Docker Docker
	// Current returns the newest desired state, or nil before one arrives.
	Current func() *agentv1.DesiredState
	// Changed returns a channel that is closed when the desired state changes.
	Changed func() <-chan struct{}
	// Connected reports whether dokd can be asked, which every job needs: one
	// waits until it can be. nil means always.
	Connected func() bool
	// URL returns where a restore downloads from.
	URL func(ctx context.Context, workload string, number uint64) (string, error)
	// Upload returns where a backup of size bytes uploads to: one URL, or one
	// for each part.
	Upload func(ctx context.Context, workload string, number uint64, size int64) (*agentv1.GetBackupURLResponse, error)
	// Files returns where a point-in-time restore downloads its base backup
	// from, and the log segments it replays.
	Files func(ctx context.Context, workload string, number uint64) (string, []*agentv1.WALFile, error)
	// Restic returns what a restic backup or restore needs, and Object asks
	// dokd about one object of its repository.
	Restic func(context.Context, *agentv1.ResticJobRequest) (*agentv1.ResticJobResponse, error)
	Object func(context.Context, *agentv1.BackupObjectRequest) (*agentv1.BackupObjectResponse, error)
	// ResticDir holds restic's caches and sockets.
	ResticDir string
	// OpenRestic runs restic; nil runs it in a container.
	OpenRestic func(context.Context, ResticSpec) (ResticShell, error)
	// OnStatus receives the status of every backup in the desired state
	// whenever one changes.
	OnStatus func([]*agentv1.BackupStatus)
	// HTTP reaches the storage; nil means one of its own.
	HTTP *http.Client
	// TempDir holds dumps on their way; empty means os.TempDir.
	TempDir string
	Log     *slog.Logger
	// Interval is how often the runner looks again without a change; 10s
	// by default.
	Interval time.Duration
	// Retry are the waits before an upload that failed is sent again; partRetries
	// by default.
	Retry []time.Duration
	// Pauses, shared with the reconciler, keep a workload stopped while
	// its volumes are copied or restored.
	Pauses *reconcile.Pauses

	mu       sync.Mutex
	statuses map[key]*agentv1.BackupStatus
	order    []key
	// copying are the workloads whose files CopyOld copies now, and copied how
	// the copies ended that outlived the agent which began them.
	copying map[string]bool
	copied  map[string]OldCopy
	// holding keeps two jobs from stopping the same workload.
	holding sync.Mutex
	// swept is the desired state whose departed services' caches are gone.
	swept *agentv1.DesiredState
}

type key struct {
	workload string
	number   uint64
}

// Timeout bounds one backup or restore.
const Timeout = 6 * time.Hour

// errLeft ends a job that left the desired state.
var errLeft = errors.New("the job is not wanted any more")

// stopping reports whether a job ended because the agent stops. The next agent
// runs it again.
func stopping(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled) && !errors.Is(context.Cause(ctx), errLeft)
}

// Clean removes the files that jobs of an agent before this one left behind:
// they can be as large as a database. It has to come before anything makes new
// ones.
func (r *Runner) Clean() {
	r.defaults()
	if r.TempDir == "" {
		return // not a folder of our own
	}
	left, _ := filepath.Glob(filepath.Join(r.TempDir, "dokforge-*"))
	for _, name := range left {
		if err := os.Remove(name); err != nil {
			r.Log.Warn("remove what an interrupted backup left", "file", name, "err", err)
		}
	}
}

func (r *Runner) defaults() {
	if r.Interval == 0 {
		r.Interval = 10 * time.Second
	}
	if r.Log == nil {
		r.Log = slog.Default()
	}
	if r.Retry == nil {
		r.Retry = partRetries
	}
	if r.HTTP == nil {
		r.HTTP = storageHTTP
	}
	if r.statuses == nil {
		r.statuses = map[key]*agentv1.BackupStatus{}
	}
}

// Run runs backups until ctx is done.
func (r *Runner) Run(ctx context.Context) {
	r.defaults()
	r.HoldCopies()
	r.sweepRestic(ctx)
	for {
		changed := r.Changed()
		r.settleCopies(ctx)
		ran := r.Pass(ctx)
		if ctx.Err() != nil {
			return
		}
		if ran {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(r.Interval):
		}
	}
}

// Pass brings the statuses in step with the desired state and runs the
// oldest queued backup, if there is one. It reports whether it ran one.
func (r *Runner) Pass(ctx context.Context) bool {
	r.defaults()
	ds := r.Current()
	if ds == nil {
		return false
	}
	if r.ResticDir != "" && ds != r.swept {
		r.swept = ds
		r.dropCaches(ds)
	}
	job := r.track(ds.GetBackups())
	if job == nil || r.Connected != nil && !r.Connected() {
		return false
	}
	r.run(ctx, job)
	return true
}

func (r *Runner) track(jobs []*agentv1.Backup) *agentv1.Backup {
	r.mu.Lock()
	defer r.mu.Unlock()
	listed := map[key]bool{}
	r.order = r.order[:0]
	var next *agentv1.Backup
	for _, j := range jobs {
		k := key{j.GetWorkload(), j.GetNumber()}
		if listed[k] {
			continue
		}
		listed[k] = true
		r.order = append(r.order, k)
		st, ok := r.statuses[k]
		if !ok {
			st = &agentv1.BackupStatus{Workload: k.workload, Number: k.number, State: agentv1.BackupState_BACKUP_STATE_QUEUED}
			r.statuses[k] = st
		}
		if next == nil && st.GetState() == agentv1.BackupState_BACKUP_STATE_QUEUED {
			next = j
		}
	}
	for k := range r.statuses {
		if !listed[k] {
			delete(r.statuses, k)
		}
	}
	r.publishLocked()
	return next
}

func (r *Runner) listed(k key) bool {
	for _, j := range r.Current().GetBackups() {
		if j.GetWorkload() == k.workload && j.GetNumber() == k.number {
			return true
		}
	}
	return false
}

func (r *Runner) setStatus(k key, st *agentv1.BackupStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.statuses[k]; !ok {
		return
	}
	st.Workload, st.Number = k.workload, k.number
	r.statuses[k] = st
	r.publishLocked()
}

func (r *Runner) publishLocked() {
	if r.OnStatus == nil {
		return
	}
	r.OnStatus(r.statusesLocked())
}

func (r *Runner) statusesLocked() []*agentv1.BackupStatus {
	out := make([]*agentv1.BackupStatus, 0, len(r.order))
	for _, k := range r.order {
		if st, ok := r.statuses[k]; ok {
			out = append(out, st)
		}
	}
	return out
}

// Statuses returns the current statuses, in desired-state order.
func (r *Runner) Statuses() []*agentv1.BackupStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statusesLocked()
}

// run runs one job and records the outcome. A job that leaves the desired
// state while it runs is stopped.
func (r *Runner) run(ctx context.Context, job *agentv1.Backup) {
	k := key{job.GetWorkload(), job.GetNumber()}
	left, leave := context.WithCancelCause(ctx)
	jobCtx, cancel := context.WithTimeout(left, Timeout)
	// The watcher stops the job if it leaves the desired state. run waits
	// for it to exit, so it never reads the desired state after run returns.
	watching := make(chan struct{})
	defer func() {
		cancel()
		<-watching
		leave(nil)
	}()
	go func() {
		defer close(watching)
		for {
			changed := r.Changed()
			if !r.listed(k) {
				leave(errLeft)
				return
			}
			select {
			case <-jobCtx.Done():
				return
			case <-changed:
			}
		}
	}()
	r.setStatus(k, &agentv1.BackupStatus{State: agentv1.BackupState_BACKUP_STATE_RUNNING})
	kind := "backup"
	switch job.GetKind() {
	case agentv1.BackupKind_BACKUP_KIND_RESTORE:
		kind = "restore"
	case agentv1.BackupKind_BACKUP_KIND_DRILL:
		kind = "drill"
	case agentv1.BackupKind_BACKUP_KIND_BASE:
		kind = "base backup"
	case agentv1.BackupKind_BACKUP_KIND_PITR:
		kind = "point-in-time restore"
	}
	r.Log.Info(kind+" started", "workload", k.workload, "number", k.number, "engine", job.GetEngine())
	start := time.Now()

	done := &agentv1.BackupStatus{}
	var size int64
	var err error
	switch {
	case kind == "drill":
		done.Counts, err = r.drill(jobCtx, job)
	case kind == "base backup":
		size, done.WalStart, err = r.base(jobCtx, job)
	case kind == "point-in-time restore":
		err = r.pitr(jobCtx, job)
	case kind == "restore" && (job.GetRestic() || job.GetEngine() == EngineVolumes):
		err = r.restoreFiles(jobCtx, job)
	case kind == "restore":
		done.Message, err = r.restore(jobCtx, job)
	case job.GetRestic():
		done, err = r.resticBackup(jobCtx, job)
		size = int64(done.GetSize())
	case job.GetEngine() == EngineVolumes:
		size, err = r.volumeBackup(jobCtx, job)
	default:
		done, err = r.backup(jobCtx, job)
		size = int64(done.GetSize())
	}
	switch {
	case ctx.Err() != nil:
		return // the agent is stopping; the job runs again when it is back
	case errors.Is(jobCtx.Err(), context.Canceled):
		r.Log.Info(kind+" canceled", "workload", k.workload, "number", k.number)
		return
	case err != nil:
		r.setStatus(k, &agentv1.BackupStatus{State: agentv1.BackupState_BACKUP_STATE_FAILED, Message: err.Error(), Counts: done.GetCounts()})
		r.Log.Warn(kind+" failed", "workload", k.workload, "number", k.number, "err", err)
	default:
		done.State, done.Size = agentv1.BackupState_BACKUP_STATE_SUCCEEDED, uint64(size)
		r.setStatus(k, done)
		r.Log.Info(kind+" succeeded", "workload", k.workload, "number", k.number, "size", size,
			"took", time.Since(start).Round(time.Second))
	}
}

// storageHTTP reaches the backup storage, which may run on this server. The
// context bounds it: a backup may be large.
var storageHTTP = &http.Client{Transport: s3.Transport}

// container returns the running container of a workload.
func (r *Runner) container(ctx context.Context, workload string) (string, error) {
	list, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelWorkload: workload})
	if err != nil {
		return "", err
	}
	for _, c := range list {
		if c.State == "running" {
			return c.ID, nil
		}
	}
	return "", fmt.Errorf("%s has no running container", workload)
}

// backup dumps the databases, gzipped, to a file and uploads it. It counts
// what they hold right after the dump, for drills to compare with; a count
// that fails leaves the backup uncounted.
func (r *Runner) backup(ctx context.Context, job *agentv1.Backup) (*agentv1.BackupStatus, error) {
	if _, ok := engines[job.GetEngine()]; !ok {
		return nil, fmt.Errorf("unknown engine %q", job.GetEngine())
	}
	id, err := r.container(ctx, job.GetWorkload())
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(r.TempDir, "dokforge-backup-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	names, note, err := r.dump(ctx, id, job.GetEngine(), f)
	if err != nil {
		return nil, err
	}
	out := &agentv1.BackupStatus{Databases: reported(names), Message: note}
	if out.Counts, err = r.count(ctx, id, job.GetEngine()); err != nil {
		r.Log.Warn("count the database after its backup", "workload", job.GetWorkload(), "number", job.GetNumber(), "err", err)
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	out.Size = uint64(size)
	return out, r.upload(ctx, job, f, size)
}

// download writes the backup a restore restores to w, as it is stored.
func (r *Runner) download(ctx context.Context, job *agentv1.Backup, w io.Writer) error {
	url, err := r.URL(ctx, job.GetWorkload(), job.GetNumber())
	if err != nil {
		return fmt.Errorf("get the download URL: %w", err)
	}
	return r.get(ctx, url, w)
}

// get writes an object to w, as it is stored.
func (r *Runner) get(ctx context.Context, url string, w io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", redact(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("download: storage answered %s%s", resp.Status, storageMessage(resp.Body))
	}
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("download: %w", redact(err))
	}
	return nil
}

// restore downloads a backup, unzips it into the container and loads it. It
// returns what someone should know of it.
func (r *Runner) restore(ctx context.Context, job *agentv1.Backup) (string, error) {
	e, ok := engines[job.GetEngine()]
	if !ok {
		return "", fmt.Errorf("unknown engine %q", job.GetEngine())
	}
	id, err := r.container(ctx, job.GetWorkload())
	if err != nil {
		return "", err
	}
	url, err := r.URL(ctx, job.GetWorkload(), job.GetNumber())
	if err != nil {
		return "", fmt.Errorf("get the download URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("download: %w", redact(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("download: storage answered %s%s", resp.Status, storageMessage(resp.Body))
	}
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		return "", fmt.Errorf("the backup is not gzipped: %w", err)
	}
	f, err := os.CreateTemp(r.TempDir, "dokforge-restore-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	size, err := io.Copy(f, zr)
	if err != nil {
		return "", fmt.Errorf("download: %w", redact(err))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if e.restore != nil {
		return r.load(ctx, id, job.GetEngine(), f, size)
	}
	if err := r.Docker.CopyFile(ctx, id, e.restoreDir, e.restoreFile, size, f); err != nil {
		return "", fmt.Errorf("copy the dump into the container: %w", err)
	}
	// The container loads the file when it starts again.
	if err := r.Docker.StopContainer(ctx, id, 30*time.Second); err != nil {
		return "", err
	}
	return "", r.Docker.StartContainer(ctx, id)
}

// redact keeps a presigned URL, which works for anyone, out of messages.
func redact(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

func storageMessage(body io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(body, 4<<10))
	s := string(b)
	if i := strings.Index(s, "<Message>"); i >= 0 {
		if j := strings.Index(s[i:], "</Message>"); j > 0 {
			return ": " + s[i+len("<Message>"):i+j]
		}
	}
	return ""
}

// tail keeps the end of what is written to it.
type tail struct {
	max int
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tail) text() string {
	s := strings.TrimSpace(strings.ToValidUTF8(string(t.buf), ""))
	if s == "" {
		return "no output"
	}
	return s
}
