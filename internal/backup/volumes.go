package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// Volume backups: a copy of the files in a service's volumes, one archive
// with a directory per volume. See docs/adr/0037-volume-backups.md.

// EngineVolumes is the engine of a volume backup.
const EngineVolumes = "volumes"

// HelperImage runs the container that empties a service's volumes and
// unpacks a backup into them. A backup only reads them, through a container
// that never starts.
const HelperImage = "alpine:3.22"

// ResticImage is restic's own image, which backs volumes up (ADR-090).
const ResticImage = "restic/restic:0.20.0"

// volumesDir is where the helper container mounts the volumes.
const volumesDir = "/volumes"

// LabelHelper marks a helper container with the workload whose volumes it
// mounts.
const LabelHelper = "dokforge.volume-helper"

// restoreFile is the archive in the helper container.
const restoreFile = "dokforge-restore.tar.gz"

// unpack empties each volume named in its arguments, then unpacks the
// archive into them as root, which keeps each file's owner and mode.
const unpack = `set -e
for v in "$@"; do find "/volumes/$v" -mindepth 1 -maxdepth 1 -exec rm -rf {} +; done
tar -xzf /` + restoreFile + ` -C /volumes`

// VolumeDocker is what volume backups need from Docker besides Docker.
// *docker.Client implements it.
type VolumeDocker interface {
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	RemoveContainer(ctx context.Context, id string) error
	WaitContainer(ctx context.Context, id string) (int, error)
	ArchiveFrom(ctx context.Context, containerID, path string) (io.ReadCloser, error)
	Logs(ctx context.Context, containerID string, opts docker.LogOptions) (string, error)
}

func (r *Runner) volumeDocker() (VolumeDocker, error) {
	d, ok := r.Docker.(VolumeDocker)
	if !ok {
		return nil, errors.New("this agent cannot back up volumes")
	}
	return d, nil
}

// hold stops the containers that use the job's volumes, if they run, for a
// volume backup or restore: the workload's, and those of others that share
// its volumes. It keeps the reconciler from starting them again. release
// starts them again; it is safe to call more than once. A pre-deploy command
// mounts the same volumes: hold waits for it to end, rather than stop a
// migration halfway. Those in own are held for this job already.
func (r *Runner) hold(ctx context.Context, job *agentv1.Backup, reason string, own ...string) (release func(), err error) {
	workloads, err := r.sharing(ctx, job)
	if err != nil {
		return nil, err
	}
	var stopped []docker.Container
	var paused []string
	released := false
	start := func() {
		if released {
			return
		}
		released = true
		for _, c := range stopped {
			// Not the job's context: the container starts even when the job
			// was canceled.
			startCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
			if err := r.Docker.StartContainer(startCtx, c.ID); err != nil {
				r.Log.Warn("start the workload after its volume backup", "workload", c.Labels[reconcile.LabelWorkload], "err", err)
			}
			cancel()
		}
		for _, w := range paused {
			r.Pauses.Resume(w)
		}
	}
	defer func() {
		if err != nil {
			start()
		}
	}()
	// Waited for before the pause, which would hide how it ended, and after
	// it, for one that started meanwhile.
	for _, w := range workloads {
		if err := r.awaitPreDeploy(ctx, w); err != nil {
			return nil, err
		}
	}
	r.holding.Lock()
	err = r.held(slices.DeleteFunc(slices.Clone(workloads), func(w string) bool { return slices.Contains(own, w) }))
	if err == nil {
		for _, w := range workloads {
			r.Pauses.Pause(w, reason)
			paused = append(paused, w)
		}
	}
	r.holding.Unlock()
	if err != nil {
		return nil, err
	}
	for _, w := range workloads {
		if err := r.awaitPreDeploy(ctx, w); err != nil {
			return nil, err
		}
		list, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelWorkload: w})
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			if !c.Running() {
				continue
			}
			if err := r.Docker.StopContainer(ctx, c.ID, 30*time.Second); err != nil {
				return nil, fmt.Errorf("stop %s: %w", w, err)
			}
			stopped = append(stopped, c)
		}
	}
	return start, nil
}

// held is an error if something else holds one of the workloads, and so may be
// halfway through its files.
func (r *Runner) held(workloads []string) error {
	for _, w := range workloads {
		if why, ok := r.Pauses.Paused(w); ok {
			return fmt.Errorf("%s is %s. Try again when that is done", w, why)
		}
	}
	return nil
}

// sharing is the job's workload, and the others here with a container that
// uses one of its volumes.
func (r *Runner) sharing(ctx context.Context, job *agentv1.Backup) ([]string, error) {
	var volumes []string
	for _, v := range job.GetVolumes() {
		volumes = append(volumes, v.GetVolume())
	}
	list, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelManaged: "true"})
	if err != nil {
		return nil, err
	}
	out := []string{job.GetWorkload()}
	for _, c := range list {
		if w := c.Labels[reconcile.LabelWorkload]; w != "" && !slices.Contains(out, w) && c.Uses(volumes...) {
			out = append(out, w)
		}
	}
	return out, nil
}

// awaitPreDeploy waits for a pre-deploy command of the workload that runs.
func (r *Runner) awaitPreDeploy(ctx context.Context, workload string) error {
	list, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelPreDeployWorkload: workload})
	if err != nil {
		return err
	}
	for _, c := range list {
		if !c.Running() {
			continue
		}
		d, err := r.volumeDocker()
		if err != nil {
			return err
		}
		if _, err := d.WaitContainer(ctx, c.ID); err != nil {
			return fmt.Errorf("wait for the pre-deploy command of %s: %w", workload, err)
		}
	}
	return nil
}

// helper creates the helper container with the job's volumes mounted under
// /volumes, pulling its image first if the node lacks it.
func (r *Runner) helper(ctx context.Context, d VolumeDocker, job *agentv1.Backup, kind string, readOnly bool, cmd []string) (string, error) {
	ok, err := d.ImageExists(ctx, HelperImage)
	if err != nil {
		return "", err
	}
	if !ok {
		if err := d.PullImage(ctx, HelperImage); err != nil {
			return "", fmt.Errorf("pull %s: %w", HelperImage, err)
		}
	}
	// One left by an agent that stopped mid-job holds the volumes: it goes.
	label := map[string]string{LabelHelper: job.GetWorkload()}
	left, err := r.Docker.ListContainers(ctx, label)
	if err != nil {
		return "", err
	}
	for _, c := range left {
		if err := d.RemoveContainer(ctx, c.ID); err != nil {
			return "", fmt.Errorf("remove an old helper container: %w", err)
		}
	}
	cfg := docker.ContainerConfig{
		Image:  HelperImage,
		Cmd:    cmd,
		Labels: map[string]string{reconcile.LabelManaged: "true", LabelHelper: job.GetWorkload()},
		HostConfig: docker.HostConfig{
			NetworkMode: "none",
		},
	}
	for _, v := range job.GetVolumes() {
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, docker.Mount{
			Type: "volume", Source: v.GetVolume(), Target: volumesDir + "/" + v.GetName(), ReadOnly: readOnly,
		})
	}
	name := fmt.Sprintf("dokforge-volume-%s-%s-%d", kind, job.GetWorkload(), job.GetNumber())
	return d.CreateContainer(ctx, name, cfg)
}

func (r *Runner) removeHelper(d VolumeDocker, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := d.RemoveContainer(ctx, id); err != nil {
		r.Log.Warn("remove the volume backup's helper container", "container", id, "err", err)
	}
}

func checkVolumes(job *agentv1.Backup) error {
	if len(job.GetVolumes()) == 0 {
		return errors.New("the service has no volumes to back up")
	}
	for _, v := range job.GetVolumes() {
		if n := v.GetName(); n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\\") || v.GetVolume() == "" {
			return fmt.Errorf("volume %q cannot be backed up", n)
		}
	}
	return nil
}

// volumeBackup copies a workload's volumes, through a helper container that
// never starts, into a gzipped tar with a directory per volume, and uploads
// it. With stop set, the workload is stopped while its volumes are copied.
func (r *Runner) volumeBackup(ctx context.Context, job *agentv1.Backup) (int64, error) {
	if err := checkVolumes(job); err != nil {
		return 0, err
	}
	d, err := r.volumeDocker()
	if err != nil {
		return 0, err
	}
	release := func() {}
	if job.GetStop() {
		if release, err = r.hold(ctx, job, fmt.Sprintf("stopped for backup #%d", job.GetNumber())); err != nil {
			return 0, err
		}
		defer release()
	} else if err := r.held([]string{job.GetWorkload()}); err != nil {
		return 0, err
	}
	id, err := r.helper(ctx, d, job, "backup", true, []string{"true"})
	if err != nil {
		return 0, fmt.Errorf("create the helper container: %w", err)
	}
	defer r.removeHelper(d, id)

	f, err := os.CreateTemp(r.TempDir, "dokforge-backup-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	rc, err := d.ArchiveFrom(ctx, id, volumesDir)
	if err != nil {
		return 0, fmt.Errorf("read the volumes: %w", err)
	}
	zw := gzip.NewWriter(f)
	err = rewrap(tar.NewReader(rc), tar.NewWriter(zw))
	rc.Close()
	if err != nil {
		return 0, fmt.Errorf("read the volumes: %w", err)
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	// The copy is made: the workload need not wait for the upload.
	release()
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	return size, r.upload(ctx, job, f, size)
}

// rewrap copies Docker's archive of /volumes, whose entries start with
// volumes/, into one whose entries start with each volume's name. Owners
// are kept as numbers only, so they unpack the same in any image.
func rewrap(tr *tar.Reader, tw *tar.Writer) error {
	prefix := path.Base(volumesDir) + "/"
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, prefix)
		if name == h.Name || name == "" {
			continue // the volumes directory itself
		}
		h.Name, h.Uname, h.Gname = name, "", ""
		if h.Typeflag == tar.TypeLink {
			h.Linkname = strings.TrimPrefix(h.Linkname, prefix)
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
	return tw.Close()
}

// checkArchive reads a volume backup and checks that every entry is inside
// one of the job's volumes. It returns the volumes the archive has.
func checkArchive(r io.Reader, job *agentv1.Backup) ([]string, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("the backup is not gzipped: %w", err)
	}
	var names []string
	for _, v := range job.GetVolumes() {
		names = append(names, v.GetName())
	}
	var have []string
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("the backup is not a tar archive: %w", err)
		}
		clean := path.Clean(h.Name)
		top, _, _ := strings.Cut(clean, "/")
		if path.IsAbs(h.Name) || clean == ".." || strings.HasPrefix(clean, "../") {
			return nil, fmt.Errorf("the backup has %q, outside its volumes", h.Name)
		}
		if h.Typeflag == tar.TypeLink && (path.IsAbs(h.Linkname) || strings.HasPrefix(path.Clean(h.Linkname), "../")) {
			return nil, fmt.Errorf("the backup links %q outside its volumes", h.Name)
		}
		if !slices.Contains(names, top) {
			return nil, fmt.Errorf("the backup has a volume %q, which the service does not have now", top)
		}
		if !slices.Contains(have, top) {
			have = append(have, top)
		}
	}
	return have, nil
}

// partlyRestored is what to say of a restore that ended halfway.
const partlyRestored = "the files are only partly restored: restore this backup again, or the one made just before it"

// restoreFiles puts a backup of files back in a workload's volumes.
func (r *Runner) restoreFiles(ctx context.Context, job *agentv1.Backup) error {
	restore := r.volumeRestore
	if job.GetRestic() {
		restore = r.resticRestore
	}
	err := restore(ctx, job)
	if err != nil && r.begunRestore(job.GetWorkload()) != nil {
		// An agent before this one began it, and this one did not get that far.
		return fmt.Errorf("%s: %w", partlyRestored, err)
	}
	return err
}

// begunRestore is a restore of a workload's files that was begun and has not
// ended, or nil.
func (r *Runner) begunRestore(workload string) *oldJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	jobs, err := r.oldJobs()
	if err != nil {
		r.Log.Error("read which files were being restored", "err", err)
	}
	for _, j := range jobs {
		if j.Workload == workload && j.Restore > 0 {
			return &j
		}
	}
	return nil
}

func heldByRestore(number uint64) string { return fmt.Sprintf("stopped to restore backup #%d", number) }

// holdRestore is hold for a restore of files. It is written down, so that an
// agent that starts again in the middle leaves the workloads stopped until the
// restore has run again: see HoldCopies.
func (r *Runner) holdRestore(ctx context.Context, job *agentv1.Backup) (release func(), err error) {
	var own []string
	if j := r.begunRestore(job.GetWorkload()); j != nil {
		own = j.Held
	}
	let, err := r.hold(ctx, job, heldByRestore(job.GetNumber()), own...)
	if err != nil {
		return nil, err
	}
	letAll := func() {
		let()
		for _, w := range own {
			r.Pauses.Resume(w)
		}
	}
	begun := oldJob{Workload: job.GetWorkload(), Restore: job.GetNumber(), Held: own}
	shared, err := r.sharing(ctx, job)
	for _, w := range shared {
		if !slices.Contains(begun.Held, w) {
			begun.Held = append(begun.Held, w)
		}
	}
	for _, v := range job.GetVolumes() {
		begun.Volumes = append(begun.Volumes, v.GetVolume())
	}
	if err == nil {
		err = r.noteOldJob(begun)
	}
	if err != nil {
		letAll()
		return nil, fmt.Errorf("write down that the restore begins: %w", err)
	}
	return func() {
		if stopping(ctx) {
			return // the next agent restores again, and then lets them go
		}
		if err := r.noteOldJob(oldJob{Workload: job.GetWorkload()}); err != nil {
			r.Log.Error("forget a restore that is over", "workload", job.GetWorkload(), "err", err)
		}
		letAll()
	}, nil
}

// volumeRestore downloads a volume backup and puts it in the workload's
// volumes: it stops the workload, empties each volume in the backup and
// unpacks the backup, in a helper container, then starts the workload again.
func (r *Runner) volumeRestore(ctx context.Context, job *agentv1.Backup) error {
	if err := checkVolumes(job); err != nil {
		return err
	}
	d, err := r.volumeDocker()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(r.TempDir, "dokforge-restore-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := r.download(ctx, job, f); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	have, err := checkArchive(f, job)
	if err != nil {
		return err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}

	release, err := r.holdRestore(ctx, job)
	if err != nil {
		return err
	}
	defer release()
	id, err := r.helper(ctx, d, job, "restore", false, append([]string{"sh", "-c", unpack, "unpack"}, have...))
	if err != nil {
		return fmt.Errorf("create the helper container: %w", err)
	}
	defer r.removeHelper(d, id)
	if err := r.Docker.CopyFile(ctx, id, "/", restoreFile, size, f); err != nil {
		return fmt.Errorf("copy the backup into the helper container: %w", err)
	}
	if err := r.Docker.StartContainer(ctx, id); err != nil {
		return fmt.Errorf("start the helper container: %w", err)
	}
	code, err := d.WaitContainer(ctx, id)
	if err != nil {
		return err
	}
	if code != 0 {
		logs, _ := d.Logs(ctx, id, docker.LogOptions{Tail: 20})
		return fmt.Errorf("%s: unpacking the backup exited with %d: %s", partlyRestored, code, lastLines(logs))
	}
	return nil
}

// lastLines is the end of a container's logs for a message, without the
// times Logs puts first.
func lastLines(logs string) string {
	out := logLines(logs)
	if len(out) == 0 {
		return "no output"
	}
	s := strings.Join(out, "; ")
	if len(s) > 1000 {
		s = s[len(s)-1000:]
	}
	return s
}

// logLines are the lines of a container's log without their times.
func logLines(logs string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(logs), "\n") {
		if _, rest, ok := strings.Cut(l, " "); ok && strings.Contains(l[:min(len(l), 40)], "T") {
			l = rest
		}
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
