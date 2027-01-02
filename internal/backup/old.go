package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// OldFolder is a folder of another platform's app on this server, and the
// volume here that gets what is in it.
type OldFolder struct {
	From   docker.Mount
	Volume string
}

// OldCopy is how a copy of another platform's files stands: running, succeeded
// or failed.
type OldCopy struct{ State, Message string }

// LabelOldCopy marks the container that copies another platform's files, with
// the workload that gets them.
const LabelOldCopy = "dokforge.old-copy"

// How copyOld ends besides 0, which is that every file is in its place.
const (
	// oldUndone is that the copy did not work and nothing changed.
	oldUndone = 3
	// oldNone is that there was no copy to finish.
	oldNone   = 4
	oldNoRoom = 5
	// oldEmpty is that there is not a single file to copy. Replacing what is
	// here with nothing helps nobody.
	oldEmpty = 6
)

// ErrOldEmpty is that the old app has no files, so that nothing changed.
var ErrOldEmpty = errors.New("there is not a single file in its folders there, so nothing was copied and nothing here changed")

// heldByCopy says why a workload is stopped.
const heldByCopy = "stopped while its files are copied"

// copyOld replaces what is in each /new/N with what is in /old/N, keeping
// owners, modes and times. The files are copied beside the old ones first and
// change places with them once all are there, so that wherever it is
// interrupted, running it again with settle either finishes it or undoes it. Its
// arguments are what to do, copy or settle, and where the folders are.
const copyOld = `o=${2:-/old}; n=${3:-/new}; s=.dokforge-copy
any() { for v in "$n"/*; do if [ -e "$v/$s" ]; then return 0; fi; done; return 1; }
# Without the mark no half of it is taken for a whole.
undo() {
  for v in "$n"/*; do rm -f "$v/$s/ready" || exit 1; done; sync
  for v in "$n"/*; do rm -rf "${v:?}/$s" || exit 1; done
}
# move takes what is in one folder to another on the same disk.
move() {
  find "$1" -mindepth 1 -maxdepth 1 ! -name "$s" ! -name "$s.done" -exec mv {} "$2/" \;
  [ -z "$(find "$1" -mindepth 1 -maxdepth 1 ! -name "$s" ! -name "$s.done" | head -n 1)" ]
}
swap() {
  for v in "$n"/*; do
    c=$v/$s
    [ -e "$c" ] || continue
    if [ ! -e "$c/out" ]; then
      mkdir -p "$c/before" && move "$v" "$c/before" && touch "$c/out" && sync || exit 1
    fi
    move "$c/new" "$v" || exit 1
    chown "$(stat -c %u:%g "$c/new")" "$v" && chmod "$(stat -c %a "$c/new")" "$v" || exit 1
    sync
    mv "$c" "$c.done" || exit 1
  done
  rm -rf "$n"/*/"$s.done"
}
settle() {
  rm -rf "$n"/*/"$s.done"
  any || return 4
  for v in "$n"/*; do
    if [ -e "$v/$s" ] && [ ! -e "$v/$s/ready" ]; then undo; return 3; fi
  done
  swap
}
settle; code=$?
if [ "$1" = settle ]; then exit $code; fi
i=0
while [ -d "$n/$i" ]; do
  if [ ! -d "$o/$i" ]; then echo "the old one has a single file there, not a folder"; exit 3; fi
  i=$((i + 1))
done
if [ -z "$(find "$o" -mindepth 2 ! -type d | head -n 1)" ]; then exit 6; fi
need=$(du -sk "$o" | cut -f1)
# A file with holes in it takes its full size once copied.
full=$(find "$o" -type f -exec stat -c %s {} + | awk '{ s += $1 } END { printf "%.0f", s / 1024 }')
if [ "$full" -gt "$need" ]; then need=$full; fi
set -- $(df -Pk "$n/0" | tail -n 1); all=$2 free=$4
` + keepFree + `
if [ $((need + keep)) -gt "$free" ]; then echo "dokforge-copy: room $need $free $keep"; exit 5; fi
i=0
while [ -d "$n/$i" ]; do
  mkdir -p "$n/$i/$s/new" && cp -a "$o/$i/." "$n/$i/$s/new/" || { undo; exit 3; }
  i=$((i + 1))
done
sync
for v in "$n"/*; do touch "$v/$s/ready" || { undo; exit 3; }; done
sync
swap`

// oldJob is a copy, or a restore of files, that was begun. It is kept in a file, so that an agent that
// starts again leaves the workloads stopped until their files are whole.
type oldJob struct {
	Workload string `json:"workload"`
	// Held are the workloads that use the volumes.
	Held    []string `json:"held"`
	Volumes []string `json:"volumes"`
	// Note is what to say of it once it is done.
	Note string `json:"note,omitempty"`
	// Restore is set for a restore of files instead, which its job in the
	// desired state does again: the job's number.
	Restore uint64 `json:"restore,omitempty"`
}

func (r *Runner) oldJobsFile() string {
	dir := r.TempDir
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "copies.json")
}

// oldJobs are the copies that were begun and not settled. Called with r.mu held.
func (r *Runner) oldJobs() ([]oldJob, error) {
	raw, err := os.ReadFile(r.oldJobsFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var jobs []oldJob
	return jobs, json.Unmarshal(raw, &jobs)
}

// noteOldJob remembers a copy that begins, or with no volumes forgets one that
// is settled.
func (r *Runner) noteOldJob(j oldJob) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	jobs, err := r.oldJobs()
	if err != nil {
		return err
	}
	jobs = slices.DeleteFunc(jobs, func(x oldJob) bool { return x.Workload == j.Workload })
	if len(j.Volumes) > 0 {
		jobs = append(jobs, j)
	}
	raw, err := json.Marshal(jobs)
	if err != nil {
		return err
	}
	return fileutil.WriteAtomic(r.oldJobsFile(), raw, 0o600)
}

// HoldCopies keeps the workloads stopped whose files were being copied or
// restored when the agent stopped. It has to come before the reconciler's first
// pass; Run then sees to them.
func (r *Runner) HoldCopies() {
	r.defaults()
	r.mu.Lock()
	defer r.mu.Unlock()
	jobs, err := r.oldJobs()
	if err != nil {
		r.Log.Error("read which files were being copied", "err", err)
	}
	for _, j := range jobs {
		if r.copying[j.Workload] {
			continue
		}
		why := heldByCopy
		if j.Restore > 0 {
			why = heldByRestore(j.Restore)
		}
		for _, w := range j.Held {
			r.Pauses.Pause(w, why)
		}
		if j.Restore > 0 {
			continue
		}
		r.settledLocked(j.Workload, OldCopy{State: "running"})
	}
}

func (r *Runner) settledLocked(workload string, c OldCopy) {
	if r.copied == nil {
		r.copied = map[string]OldCopy{}
	}
	r.copied[workload] = c
}

// OldCopy is how a copy of files stands that an earlier agent began; its state
// is empty if there was none.
func (r *Runner) OldCopy(workload string) OldCopy {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.copied[workload]
}

// settleCopies finishes or undoes the copies nobody looks after, and lets the
// workloads go once their files are whole.
func (r *Runner) settleCopies(ctx context.Context) {
	r.mu.Lock()
	jobs, err := r.oldJobs()
	jobs = slices.DeleteFunc(jobs, func(j oldJob) bool { return r.copying[j.Workload] })
	r.mu.Unlock()
	if err != nil {
		r.Log.Error("read which files were being copied", "err", err)
		return
	}
	for _, j := range jobs {
		if j.Restore > 0 {
			if err := r.settleRestore(ctx, j); err != nil {
				r.Log.Warn("let a service go whose restore was given up", "workload", j.Workload, "err", err)
			}
			continue
		}
		end, err := r.settleOld(ctx, j)
		if err == nil {
			err = r.noteOldJob(oldJob{Workload: j.Workload})
		}
		if err != nil {
			r.Log.Error("put the files right after a copy that was interrupted", "workload", j.Workload, "err", err)
			end = OldCopy{State: "failed", Message: "The copy was interrupted, and its files are not all in place. The service stays stopped while DokForge keeps trying to put that right: " + err.Error()}
		}
		r.mu.Lock()
		r.settledLocked(j.Workload, end)
		r.mu.Unlock()
		if err == nil {
			for _, w := range j.Held {
				r.Pauses.Resume(w)
			}
		}
	}
}

// settleRestore lets the workloads go that wait for a restore which dokd has
// given up. One it still asks for runs again, and lets them go itself.
func (r *Runner) settleRestore(ctx context.Context, j oldJob) error {
	if r.Current() == nil || r.listed(key{j.Workload, j.Restore}) {
		return nil
	}
	d, err := r.volumeDocker()
	if err != nil {
		return err
	}
	left, err := r.Docker.ListContainers(ctx, map[string]string{LabelHelper: j.Workload})
	if err != nil {
		return err
	}
	for _, c := range left {
		if err := d.RemoveContainer(ctx, c.ID); err != nil {
			return err
		}
	}
	if err := r.noteOldJob(oldJob{Workload: j.Workload}); err != nil {
		return err
	}
	for _, w := range j.Held {
		r.Pauses.Resume(w)
	}
	return nil
}

// settleOld finishes or undoes one copy.
func (r *Runner) settleOld(ctx context.Context, j oldJob) (OldCopy, error) {
	d, err := r.volumeDocker()
	if err != nil {
		return OldCopy{}, err
	}
	if err := r.dropOldCopy(ctx, d, j.Workload); err != nil {
		return OldCopy{}, err
	}
	again := OldCopy{State: "failed", Message: "The server's agent restarted while the files were copied. Nothing here changed. Copy them again."}
	if gone, err := goneVolumes(ctx, d, j.Volumes); err != nil {
		return OldCopy{}, err
	} else if len(gone) > 0 {
		return OldCopy{State: "failed", Message: "The volume the files were copied to was deleted meanwhile."}, nil
	}
	code, logs, err := r.runOldCopy(ctx, d, j.Workload, "settle", nil, j.Volumes)
	switch {
	case err != nil:
		return OldCopy{}, err
	case code == 0:
		return OldCopy{State: "succeeded", Message: j.Note}, nil
	case code == oldUndone:
		return again, nil
	case code == oldNone:
		again.Message = "The server's agent restarted while the files were copied, so it is not known whether all are here. Copy them again."
		return again, nil
	}
	return OldCopy{}, fmt.Errorf("it ended with %d: %s", code, lastLines(logs))
}

// goneVolumes are those of volumes that this server does not have. Docker would
// make them, and empty.
func goneVolumes(ctx context.Context, d VolumeDocker, volumes []string) ([]string, error) {
	l, ok := d.(interface {
		ListVolumes(ctx context.Context, labels map[string]string) ([]docker.Volume, error)
	})
	if !ok || len(volumes) == 0 {
		return nil, nil
	}
	list, err := l.ListVolumes(ctx, nil)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(volumes), func(v string) bool {
		return slices.ContainsFunc(list, func(x docker.Volume) bool { return x.Name == v })
	}), nil
}

// dropOldCopy removes a container that still copies files to a workload.
func (r *Runner) dropOldCopy(ctx context.Context, d VolumeDocker, workload string) error {
	left, err := r.Docker.ListContainers(ctx, map[string]string{LabelOldCopy: workload})
	if err != nil {
		return err
	}
	for _, c := range left {
		if err := d.RemoveContainer(ctx, c.ID); err != nil {
			return fmt.Errorf("remove the container of an earlier copy: %w", err)
		}
	}
	return nil
}

// runOldCopy runs copyOld in a container and waits for it.
func (r *Runner) runOldCopy(ctx context.Context, d VolumeDocker, workload, do string, from []docker.Mount, volumes []string) (code int, logs string, err error) {
	if ok, err := d.ImageExists(ctx, HelperImage); err != nil {
		return 0, "", err
	} else if !ok {
		if err := d.PullImage(ctx, HelperImage); err != nil {
			return 0, "", fmt.Errorf("pull %s: %w", HelperImage, err)
		}
	}
	cfg := docker.ContainerConfig{
		Image:      HelperImage,
		Cmd:        []string{"sh", "-c", copyOld, "sh", do},
		Labels:     map[string]string{reconcile.LabelManaged: "true", LabelOldCopy: workload},
		HostConfig: docker.HostConfig{NetworkMode: "none"},
	}
	for i, m := range from {
		m.Target, m.ReadOnly = fmt.Sprintf("/old/%d", i), true
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, m)
	}
	for i, v := range volumes {
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, docker.Mount{Type: "volume", Source: v, Target: fmt.Sprintf("/new/%d", i)})
	}
	id, err := d.CreateContainer(ctx, fmt.Sprintf("dokforge-old-copy-%s-%d", workload, time.Now().UnixNano()), cfg)
	if err != nil {
		return 0, "", fmt.Errorf("create the container that copies: %w", err)
	}
	defer r.removeHelper(d, id)
	if err := r.Docker.StartContainer(ctx, id); err != nil {
		return 0, "", fmt.Errorf("start the container that copies: %w", err)
	}
	if code, err = d.WaitContainer(ctx, id); err != nil {
		return 0, "", err
	}
	if code != 0 {
		logs, _ = d.Logs(ctx, id, docker.LogOptions{Tail: 20})
	}
	return code, logs, nil
}

// CopyOld replaces the files in a workload's volumes with those of another
// platform's app on this server. The workload is stopped meanwhile; the old
// app is only read. Note is what OldCopy says of it, should the agent stop before
// it is done.
func (r *Runner) CopyOld(ctx context.Context, workload string, folders []OldFolder, note string) error {
	r.defaults()
	if len(folders) == 0 {
		return errors.New("it has no volumes")
	}
	d, err := r.volumeDocker()
	if err != nil {
		return err
	}
	job := &agentv1.Backup{Workload: workload}
	var from []docker.Mount
	var theirs []string
	begun := oldJob{Workload: workload, Note: note}
	for i, f := range folders {
		job.Volumes = append(job.Volumes, &agentv1.BackupVolume{Name: fmt.Sprint(i), Volume: f.Volume})
		from, begun.Volumes = append(from, f.From), append(begun.Volumes, f.Volume)
		if f.From.Type == "volume" {
			theirs = append(theirs, f.From.Source)
		}
	}
	if err := checkVolumes(job); err != nil {
		return err
	}
	// The old platform may have cleaned up the volumes of what is stopped.
	if gone, err := goneVolumes(ctx, d, theirs); err != nil {
		return err
	} else if len(gone) > 0 {
		return fmt.Errorf("the old app's volume %s is no longer on this server, so there is nothing to copy. Nothing here changed", strings.Join(gone, ", "))
	}
	// Docker would make a missing volume, and without the labels DokForge
	// knows its own by.
	mine, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelWorkload: workload})
	if err != nil {
		return err
	}
	if len(mine) == 0 {
		return errors.New("it has not started here yet, so it has no folders")
	}
	if begun.Held, err = r.sharing(ctx, job); err != nil {
		return err
	}
	release, err := r.hold(ctx, job, heldByCopy)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if r.copying == nil {
		r.copying = map[string]bool{}
	}
	r.copying[workload] = true
	delete(r.copied, workload)
	r.mu.Unlock()
	settled := false
	defer func() {
		if settled {
			if err := r.noteOldJob(oldJob{Workload: workload}); err != nil {
				r.Log.Error("forget a copy that is done", "workload", workload, "err", err)
			}
			release()
		}
		// If it is not, Run puts the files right and lets the workload go.
		r.mu.Lock()
		delete(r.copying, workload)
		r.mu.Unlock()
	}()
	if err := r.noteOldJob(begun); err != nil {
		settled = true
		return fmt.Errorf("write down that the copy begins: %w", err)
	}
	if err := r.dropOldCopy(ctx, d, workload); err != nil {
		settled = true
		return err
	}
	code, logs, err := r.runOldCopy(ctx, d, workload, "copy", from, begun.Volumes)
	notes, rest := CopySaid(strings.Join(logLines(logs), "\n"))
	switch {
	case err != nil:
		return fmt.Errorf("the copy was interrupted: %w. DokForge puts the files right and then starts the service again", err)
	case code == 0:
		settled = true
		return nil
	case code == oldEmpty:
		settled = true
		return ErrOldEmpty
	case code == oldNoRoom:
		settled = true
		return errors.New(strings.Join(append(notes, "Nothing here changed."), " "))
	case code == oldUndone:
		settled = true
		return fmt.Errorf("Nothing here changed. If the old app was running, its files may have moved meanwhile: stop it there and copy again. What went wrong: %s", rest) //nolint:staticcheck // shown to people as it is
	}
	return fmt.Errorf("copying ended with %d. DokForge puts the files right and then starts the service again. What went wrong: %s", code, rest)
}
