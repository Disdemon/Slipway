package backup

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
)

// Volume backups with restic: only what changed is sent, encrypted, into a
// repository of the service's own. See docs/adr/0090-restic-volume-backups.md.

// volumesRel is the volumes as restic names them, from the folder they are
// in; a snapshot has them under it.
const volumesRel = "volumes"

// resticJob is one backup or restore with its restic open.
type resticJob struct {
	r     *Runner
	job   *agentv1.Backup
	info  *agentv1.ResticJobResponse
	repo  *repository
	shell ResticShell
}

func (r *Runner) openJob(ctx context.Context, job *agentv1.Backup, readOnly bool) (*resticJob, error) {
	if r.Restic == nil || r.Object == nil || r.ResticDir == "" {
		return nil, errors.New("this agent cannot back up with restic")
	}
	info, err := r.Restic(ctx, &agentv1.ResticJobRequest{Workload: job.GetWorkload(), Number: job.GetNumber()})
	if err != nil {
		return nil, fmt.Errorf("open the backup repository: %w", err)
	}
	cache, err := r.cacheFor(info.GetRepository(), job.GetWorkload())
	if err != nil {
		return nil, err
	}
	repo := r.serve(&agentv1.BackupObjectRequest{Workload: job.GetWorkload(), Number: job.GetNumber()})
	spec := ResticSpec{Workload: job.GetWorkload(), Role: "job", ID: fmt.Sprint(job.GetNumber()),
		Cache: cache, Repository: repo, Password: info.GetPassword()}
	for _, v := range job.GetVolumes() {
		spec.Mounts = append(spec.Mounts, docker.Mount{Type: "volume", Source: v.GetVolume(),
			Target: volumesDir + "/" + v.GetName(), ReadOnly: readOnly})
	}
	shell, err := r.openRestic(ctx, spec)
	if err != nil {
		return nil, err
	}
	return &resticJob{r: r, job: job, info: info, repo: repo, shell: shell}, nil
}

func (r *Runner) openRestic(ctx context.Context, spec ResticSpec) (ResticShell, error) {
	if r.OpenRestic != nil {
		return r.OpenRestic(ctx, spec)
	}
	return r.openContainer(ctx, spec)
}

// serve is the repository of a job or a download, whose requests to slipd
// say which it is.
func (r *Runner) serve(who *agentv1.BackupObjectRequest) *repository {
	return &repository{http: r.HTTP, ask: func(ctx context.Context, op agentv1.ObjectOp, typ, name string, size int64) (*agentv1.BackupObjectResponse, error) {
		return r.Object(ctx, &agentv1.BackupObjectRequest{Workload: who.GetWorkload(), Number: who.GetNumber(),
			Session: who.GetSession(), Op: op, Type: typ, Name: name, Size: uint64(size)})
	}}
}

// run runs one restic command that is to succeed, and returns its output.
func (j *resticJob) run(ctx context.Context, args ...string) ([]byte, error) {
	var out bytes.Buffer
	stderr := &tail{max: 2 << 10}
	code, err := j.shell.Run(ctx, args, &out, stderr)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, j.failed(args[0], code, stderr.text())
	}
	return out.Bytes(), nil
}

func (j *resticJob) failed(command string, code int, output string) error {
	if why := j.repo.reason(); why != "" {
		output += " (" + why + ")"
	}
	return fmt.Errorf("restic %s exited with %d: %s", command, code, output)
}

// pass is what one run of restic backup made.
type pass struct {
	snapshot    string
	size, added uint64
	// note says which files disappeared while they were copied.
	note string
}

// backupOnce makes one snapshot of the volumes. With live set, the service
// runs meanwhile: a file that goes before it is read is only noted. Any other
// file that cannot be read fails it, and its snapshot is returned with the
// error.
func (j *resticJob) backupOnce(ctx context.Context, live bool) (pass, error) {
	var p pass
	var unread, vanished []string
	stdout := &lines{each: func(line []byte) {
		var m struct {
			Type     string `json:"message_type"`
			Snapshot string `json:"snapshot_id"`
			Size     uint64 `json:"total_bytes_processed"`
			Added    uint64 `json:"data_added_packed"`
		}
		if json.Unmarshal(line, &m) == nil && m.Type == "summary" {
			p.snapshot, p.size, p.added = m.Snapshot, m.Size, m.Added
		}
	}}
	other := &tail{max: 2 << 10}
	stderr := &lines{each: func(line []byte) {
		var m struct {
			Type  string `json:"message_type"`
			Item  string `json:"item"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &m) != nil || m.Type != "error" {
			_, _ = other.Write(append(line, '\n'))
			return
		}
		msg := strings.TrimPrefix(m.Item, "/") + ": " + m.Error.Message
		if gone(m.Error.Message) {
			vanished = append(vanished, msg)
		} else {
			unread = append(unread, msg)
		}
	}}
	code, err := j.shell.Run(ctx, []string{"backup", volumesRel, "--json", "--no-scan",
		"--host", "slipway-" + j.info.GetRepository(), "--tag", fmt.Sprintf("slipway-%d", j.job.GetNumber())}, stdout, stderr)
	stdout.flush()
	stderr.flush()
	switch {
	case err != nil:
		return p, err
	case code == 3 && p.snapshot != "" && live && len(unread) == 0 && len(vanished) > 0:
		p.note = fmt.Sprintf("%d file(s) disappeared while they were copied, such as %s", len(vanished), vanished[0])
		return p, nil
	case code == 3:
		all := append(unread, vanished...)
		if len(all) == 0 {
			return p, j.failed("backup", code, other.text())
		}
		return p, fmt.Errorf("%d file(s) could not be read, such as %s", len(all), all[0])
	case code != 0:
		return p, j.failed("backup", code, other.text())
	case p.snapshot == "":
		return p, errors.New("restic backup did not say which snapshot it made")
	}
	return p, nil
}

// gone reports whether an error is of a file that is not there any more.
func gone(message string) bool {
	return strings.Contains(message, "no such file or directory") ||
		strings.Contains(message, "cannot find the file") || strings.Contains(message, "cannot find the path")
}

// resticBackup makes a snapshot of a workload's volumes. With stop set, a
// first pass copies them while the service runs, so that it is stopped only
// for what changed since.
func (r *Runner) resticBackup(ctx context.Context, job *agentv1.Backup) (*agentv1.BackupStatus, error) {
	if err := checkVolumes(job); err != nil {
		return nil, err
	}
	j, err := r.openJob(ctx, job, true)
	if err != nil {
		return nil, err
	}
	defer j.shell.Close()
	if err := j.prepare(ctx); err != nil {
		return nil, err
	}
	p, err := j.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	out := &agentv1.BackupStatus{Size: p.size, Added: p.added, Snapshot: p.snapshot, Message: p.note}
	if j.info.GetCheck() {
		if _, err := j.run(ctx, "check"); err != nil {
			return nil, fmt.Errorf("the backup repository failed its weekly check, so this backup cannot be relied on: %w", err)
		}
		out.Checked = true
	}
	j.forget(ctx, out)
	return out, nil
}

// prepare makes the repository if there is none, and removes the locks a job
// that was cut off left: slipd runs one job of a service at a time.
func (j *resticJob) prepare(ctx context.Context) error {
	resp, err := j.repo.ask(ctx, agentv1.ObjectOp_OBJECT_OP_STAT, "config", "", 0)
	if err != nil {
		return fmt.Errorf("look at the backup repository: %w", err)
	}
	if !resp.GetExists() {
		_, err = j.run(ctx, "init")
		return err
	}
	_, err = j.run(ctx, "unlock", "--remove-all")
	return err
}

func (j *resticJob) snapshot(ctx context.Context) (pass, error) {
	if !j.job.GetStop() {
		if err := j.r.held([]string{j.job.GetWorkload()}); err != nil {
			return pass{}, err
		}
		p, err := j.backupOnce(ctx, true)
		if err != nil {
			j.drop(ctx, p.snapshot)
		}
		return p, err
	}
	// Files that change or go during this pass are read again by the next.
	first, err := j.backupOnce(ctx, true)
	if err != nil && first.snapshot == "" {
		return pass{}, err
	}
	release, err := j.r.hold(ctx, j.job, fmt.Sprintf("stopped for backup #%d", j.job.GetNumber()))
	if err != nil {
		j.drop(ctx, first.snapshot)
		return pass{}, err
	}
	p, err := j.backupOnce(ctx, false)
	release()
	j.drop(ctx, first.snapshot)
	if err != nil {
		j.drop(ctx, p.snapshot)
		return pass{}, err
	}
	p.added += first.added
	return p, nil
}

// drop forgets a snapshot this job made and does not keep.
func (j *resticJob) drop(ctx context.Context, snapshot string) {
	if snapshot == "" {
		return
	}
	if _, err := j.run(ctx, "forget", snapshot); err != nil {
		j.r.Log.Warn("forget a snapshot that is not kept", "workload", j.job.GetWorkload(), "number", j.job.GetNumber(), "err", err)
	}
}

// snapshots are the IDs of the repository's snapshots.
func (j *resticJob) snapshots(ctx context.Context) ([]string, error) {
	out, err := j.run(ctx, "snapshots", "--json")
	if err != nil {
		return nil, err
	}
	var list []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("read the snapshots: %w", err)
	}
	ids := make([]string, len(list))
	for i, s := range list {
		ids[i] = s.ID
	}
	return ids, nil
}

// forget removes the snapshots slipd no longer keeps, and the data only they
// used. A failure does not fail the backup: slipd asks again with the next.
func (j *resticJob) forget(ctx context.Context, out *agentv1.BackupStatus) {
	old := j.info.GetForget()
	if len(old) == 0 {
		return
	}
	note := func(err error) {
		j.r.Log.Warn("clear out old snapshots", "workload", j.job.GetWorkload(), "number", j.job.GetNumber(), "err", err)
		out.Message = strings.TrimPrefix(out.Message+"; old backups could not be cleared out, which is tried again next time: "+err.Error(), "; ")
	}
	have, err := j.snapshots(ctx)
	if err != nil {
		note(err)
		return
	}
	args := []string{"prune"}
	var there []string
	for _, id := range old {
		if slices.Contains(have, id) {
			there = append(there, id)
		}
	}
	if len(there) > 0 {
		args = append(append([]string{"forget"}, there...), "--prune")
	}
	if _, err := j.run(ctx, args...); err != nil {
		note(err)
		// A prune can fail after the snapshots are gone.
		if have, err = j.snapshots(ctx); err != nil {
			return
		}
	} else {
		have = nil
	}
	for _, id := range old {
		if !slices.Contains(have, id) {
			out.Forgotten = append(out.Forgotten, id)
		}
	}
}

// resticRestore puts a snapshot's volumes back: the files are as they were,
// and those made since are gone. The service is stopped meanwhile.
func (r *Runner) resticRestore(ctx context.Context, job *agentv1.Backup) error {
	if err := checkVolumes(job); err != nil {
		return err
	}
	j, err := r.openJob(ctx, job, false)
	if err != nil {
		return err
	}
	defer j.shell.Close()
	snapshot := j.info.GetSnapshot()
	if snapshot == "" {
		return errors.New("the backup names no snapshot")
	}
	if _, err := j.run(ctx, "unlock", "--remove-all"); err != nil {
		return err
	}
	// Looked at before anything stops: only the volumes both have.
	out, err := j.run(ctx, "ls", "--json", snapshot, "/"+volumesRel)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		var node struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &node) == nil && node.Type == "dir" {
			have[node.Path] = true
		}
	}
	args := []string{"restore", snapshot + ":/" + volumesRel, "--target", volumesRel, "--delete"}
	n := len(args)
	for _, v := range job.GetVolumes() {
		if have["/"+volumesRel+"/"+v.GetName()] {
			args = append(args, "--include", "/"+v.GetName())
		}
	}
	if len(args) == n {
		return errors.New("the backup has none of the volumes the service has now")
	}
	release, err := r.hold(ctx, job, fmt.Sprintf("stopped to restore backup #%d", job.GetNumber()))
	if err != nil {
		return err
	}
	defer release()
	if _, err = j.run(ctx, args...); err != nil {
		return fmt.Errorf("the files are only partly restored: restore this backup again, or the one made just before it: %w", err)
	}
	return nil
}

// dumpTime bounds one download.
const dumpTime = 30 * time.Minute

// DumpSender takes the archive of a download.
type DumpSender interface {
	Send(*agentv1.SendDumpRequest) error
	CloseAndRecv() (*agentv1.SendDumpResponse, error)
}

// Dump starts sending a snapshot as a gzipped tar archive with a folder per
// volume. It returns once restic can run; the sending goes on after it.
func (r *Runner) Dump(ctx context.Context, req *agentv1.StartDumpRequest, open func(context.Context) (DumpSender, error)) error {
	r.defaults()
	if r.Object == nil || len(req.GetSession()) < 8 {
		return errors.New("this agent cannot send that backup")
	}
	ctx, cancel := context.WithTimeout(ctx, dumpTime)
	repo := r.serve(&agentv1.BackupObjectRequest{Session: req.GetSession()})
	shell, err := r.openRestic(ctx, ResticSpec{Workload: "download", Role: "dump", ID: req.GetSession()[:8],
		Repository: repo, Password: req.GetPassword()})
	if err != nil {
		cancel()
		return err
	}
	go func() {
		defer cancel()
		defer shell.Close()
		if err := send(ctx, shell, repo, req, open); err != nil {
			r.Log.Warn("send a backup for download", "err", err)
		}
	}()
	return nil
}

func send(ctx context.Context, shell ResticShell, repo *repository, req *agentv1.StartDumpRequest,
	open func(context.Context) (DumpSender, error)) error {
	stream, err := open(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(&agentv1.SendDumpRequest{Session: req.GetSession()}); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A download the other side gave up on ends restic.
	w := &chunks{send: stream.Send, cancel: cancel}
	bw := bufio.NewWriterSize(w, 1<<20)
	zw := gzip.NewWriter(bw)
	stderr := &tail{max: 2 << 10}
	code, err := shell.Run(ctx, []string{"dump", "--no-lock", "--archive", "tar", req.GetSnapshot() + ":/" + volumesRel, "/"}, zw, stderr)
	if err == nil && code != 0 {
		err = fmt.Errorf("restic dump exited with %d: %s %s", code, stderr.text(), repo.reason())
	}
	if err == nil {
		err = errors.Join(zw.Close(), bw.Flush())
	}
	if err != nil {
		_ = stream.Send(&agentv1.SendDumpRequest{Error: err.Error()})
	}
	if _, cerr := stream.CloseAndRecv(); err == nil {
		err = cerr
	}
	return err
}

// chunks sends what is written to it.
type chunks struct {
	send   func(*agentv1.SendDumpRequest) error
	cancel func()
}

func (c *chunks) Write(p []byte) (int, error) {
	if err := c.send(&agentv1.SendDumpRequest{Chunk: bytes.Clone(p)}); err != nil {
		c.cancel()
		return 0, err
	}
	return len(p), nil
}

// lines calls each for every line written to it.
type lines struct {
	each func([]byte)
	buf  []byte
}

func (l *lines) Write(p []byte) (int, error) {
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.each(l.buf[:i])
		l.buf = l.buf[i+1:]
	}
}

func (l *lines) flush() {
	if len(l.buf) > 0 {
		l.each(l.buf)
		l.buf = nil
	}
}

// The cache restic keeps of a repository, one directory per service, with
// the workload it is of beside it.

const cacheWorkload = "workload"

func (r *Runner) cacheFor(repository, workload string) (string, error) {
	if repository == "" || repository != filepath.Base(repository) || strings.HasPrefix(repository, ".") {
		return "", errors.New("the backup repository has no usable name")
	}
	dir := filepath.Join(r.ResticDir, "cache", repository)
	cache := filepath.Join(dir, "restic")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return "", err
	}
	return cache, os.WriteFile(filepath.Join(dir, cacheWorkload), []byte(workload), 0o600)
}

// dropCaches removes the caches of services that have left the node.
func (r *Runner) dropCaches(ds *agentv1.DesiredState) {
	root := filepath.Join(r.ResticDir, "cache")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	here := map[string]bool{}
	for _, w := range ds.GetWorkloads() {
		here[w.GetName()] = true
	}
	for _, b := range ds.GetBackups() {
		here[b.GetWorkload()] = true
	}
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if name, err := os.ReadFile(filepath.Join(dir, cacheWorkload)); err == nil && !here[string(name)] {
			if err := os.RemoveAll(dir); err != nil {
				r.Log.Warn("remove a backup cache", "dir", dir, "err", err)
			}
		}
	}
}
