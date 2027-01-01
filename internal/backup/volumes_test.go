package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// fakeVolumeDocker adds what volume backups need to fakeDocker.
type fakeVolumeDocker struct {
	*fakeDocker
	pauses   *reconcile.Pauses
	mu       sync.Mutex
	created  []docker.ContainerConfig
	started  []string
	removed  []string
	exit     int
	archive  []byte
	pausedAt []bool // whether shop-db was paused when the files were read
	// migrating is true while a pre-deploy command, p1, runs.
	migrating bool
	events    []string
	// sharing also mounts the volume of shop-db.
	sharing bool
}

func (d *fakeVolumeDocker) ImageExists(context.Context, string) (bool, error) { return true, nil }
func (d *fakeVolumeDocker) PullImage(context.Context, string) error           { return nil }

func (d *fakeVolumeDocker) CreateContainer(_ context.Context, _ string, cfg docker.ContainerConfig) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.created = append(d.created, cfg)
	return "h1", nil
}

func (d *fakeVolumeDocker) StartContainer(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.started = append(d.started, id)
	return nil
}

func (d *fakeVolumeDocker) RemoveContainer(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.removed = append(d.removed, id)
	return nil
}

func (d *fakeVolumeDocker) WaitContainer(_ context.Context, id string) (int, error) {
	if id == "p1" {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.events, d.migrating = append(d.events, "waited for p1"), false
		return 0, nil
	}
	return d.exit, nil
}

func (d *fakeVolumeDocker) ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error) {
	if labels[reconcile.LabelPreDeployWorkload] == "shop-db" {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.migrating {
			return []docker.Container{{ID: "p1", State: "running"}}, nil
		}
		return nil, nil
	}
	c2 := docker.Container{ID: "c2", State: "running", Labels: map[string]string{reconcile.LabelWorkload: "shop-worker"}}
	json.Unmarshal([]byte(`[{"Type":"volume","Name":"dokforge-shop-content"}]`), &c2.Mounts)
	if d.sharing && labels[reconcile.LabelManaged] != "" {
		return []docker.Container{c2, {ID: "c3", State: "running", Labels: map[string]string{reconcile.LabelWorkload: "shop-web"}}}, nil
	}
	if d.sharing && labels[reconcile.LabelWorkload] == "shop-worker" {
		return []docker.Container{c2}, nil
	}
	return d.fakeDocker.ListContainers(ctx, labels)
}

func (d *fakeVolumeDocker) StopContainer(_ context.Context, id string, _ time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, "stopped "+id)
	return nil
}

func (d *fakeVolumeDocker) Logs(context.Context, string, docker.LogOptions) (string, error) {
	return "2026-12-12T10:00:00.000Z tar: write error: No space left on device\n", nil
}

func (d *fakeVolumeDocker) ArchiveFrom(_ context.Context, id, path string) (io.ReadCloser, error) {
	_, paused := d.pauses.Paused("shop-db")
	d.pausedAt = append(d.pausedAt, paused)
	return io.NopCloser(bytes.NewReader(d.archive)), nil
}

type entry struct {
	name, body, link string
	dir              bool
	uid              int
}

func tarOf(t *testing.T, gzipped bool, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	var w io.Writer = &b
	var zw *gzip.Writer
	if gzipped {
		zw = gzip.NewWriter(&b)
		w = zw
	}
	tw := tar.NewWriter(w)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Uid: e.uid, Gid: e.uid, Uname: "node", Gname: "node"}
		switch {
		case e.dir:
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		case e.link != "":
			h.Typeflag, h.Linkname, h.Size = tar.TypeLink, e.link, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, e.body)
	}
	tw.Close()
	if zw != nil {
		zw.Close()
	}
	return b.Bytes()
}

func volumeJob(number uint64, kind agentv1.BackupKind, stop bool) *agentv1.Backup {
	return &agentv1.Backup{Workload: "shop-db", Number: number, Engine: EngineVolumes, Kind: kind, Stop: stop,
		Volumes: []*agentv1.BackupVolume{{Name: "content", Volume: "dokforge-shop-content"}, {Name: "uploads", Volume: "dokforge-shop-uploads"}}}
}

func newVolumeRunner(t *testing.T, jobs ...*agentv1.Backup) (*Runner, *fakeVolumeDocker, *map[string][]byte) {
	d := &fakeVolumeDocker{fakeDocker: &fakeDocker{}, pauses: &reconcile.Pauses{}}
	r, stored := newRunner(t, d.fakeDocker, jobs...)
	r.Docker = d
	r.Pauses = d.pauses
	return r, d, stored
}

// TestVolumeBackupWaitsForPreDeploy checks a backup with stop lets a running
// pre-deploy command end before it stops anything, rather than copy under it
// or kill it.
func TestVolumeBackupWaitsForPreDeploy(t *testing.T) {
	r, d, _ := newVolumeRunner(t, volumeJob(1, agentv1.BackupKind_BACKUP_KIND_BACKUP, true))
	d.archive = tarOf(t, false, entry{name: "volumes/", dir: true}, entry{name: "volumes/content/", dir: true})
	d.migrating = true
	for r.Pass(context.Background()) {
	}
	if st := r.Statuses(); len(st) != 1 || st[0].GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED {
		t.Fatalf("%v", st)
	}
	if !slices.Equal(d.events, []string{"waited for p1", "stopped c1"}) {
		t.Fatalf("events %v", d.events)
	}
}

func TestVolumeBackup(t *testing.T) {
	for _, stop := range []bool{false, true} {
		r, d, stored := newVolumeRunner(t, volumeJob(1, agentv1.BackupKind_BACKUP_KIND_BACKUP, stop))
		d.archive = tarOf(t, false,
			entry{name: "volumes/", dir: true},
			entry{name: "volumes/content/", dir: true, uid: 1000},
			entry{name: "volumes/content/a.txt", body: "hello", uid: 1000},
			entry{name: "volumes/content/b.txt", link: "volumes/content/a.txt", uid: 1000},
			entry{name: "volumes/uploads/", dir: true},
		)
		for r.Pass(context.Background()) {
		}
		st := r.Statuses()
		if len(st) != 1 || st[0].GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED {
			t.Fatalf("stop=%v: %v", stop, st)
		}
		// The helper mounts each volume read-only and is never started.
		cfg := d.created[0]
		if len(cfg.HostConfig.Mounts) != 2 || !cfg.HostConfig.Mounts[0].ReadOnly || cfg.HostConfig.Mounts[1].Target != "/volumes/uploads" ||
			cfg.HostConfig.Mounts[0].Source != "dokforge-shop-content" || cfg.HostConfig.NetworkMode != "none" || cfg.Image != HelperImage {
			t.Fatalf("helper %+v", cfg)
		}
		if !slices.Equal(d.removed, []string{"h1"}) || slices.Contains(d.started, "h1") {
			t.Fatalf("helper started %v removed %v", d.started, d.removed)
		}
		// Stopping is opt-in: the workload is paused while its files are
		// read, and started again after.
		if d.pausedAt[0] != stop || (stop && !slices.Equal(d.started, []string{"c1"})) || (!stop && len(d.started) != 0) {
			t.Fatalf("stop=%v: paused %v started %v", stop, d.pausedAt, d.started)
		}
		if _, paused := d.pauses.Paused("shop-db"); paused {
			t.Fatal("still paused")
		}
		// The archive has a directory per volume and numeric owners.
		zr, err := gzip.NewReader(bytes.NewReader((*stored)["/b/backup"]))
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(zr)
		var names []string
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, h.Name)
			if h.Uname != "" || (h.Name == "content/a.txt" && h.Uid != 1000) || (h.Typeflag == tar.TypeLink && h.Linkname != "content/a.txt") {
				t.Fatalf("entry %+v", h)
			}
		}
		if !slices.Equal(names, []string{"content/", "content/a.txt", "content/b.txt", "uploads/"}) {
			t.Fatalf("names %v", names)
		}
	}
}

// TestVolumeRestoreStopsSharers checks that a service which uses the same
// volume does not write while it is emptied and filled, and others go on.
func TestVolumeRestoreStopsSharers(t *testing.T) {
	r, d, stored := newVolumeRunner(t, volumeJob(2, agentv1.BackupKind_BACKUP_KIND_RESTORE, false))
	d.sharing = true
	(*stored)["/b/restore"] = tarOf(t, true, entry{name: "content/", dir: true})
	for r.Pass(context.Background()) {
	}
	if !slices.Equal(d.events, []string{"stopped c1", "stopped c2"}) || !slices.Equal(d.started, []string{"h1", "c1", "c2"}) {
		t.Fatalf("events %v started %v", d.events, d.started)
	}
	for _, w := range []string{"shop-db", "shop-worker"} {
		if _, paused := d.pauses.Paused(w); paused {
			t.Errorf("%s is still paused", w)
		}
	}
}

func TestVolumeRestore(t *testing.T) {
	restore := volumeJob(2, agentv1.BackupKind_BACKUP_KIND_RESTORE, false)
	good := tarOf(t, true, entry{name: "content/", dir: true}, entry{name: "content/a.txt", body: "hello", uid: 1000})

	r, d, stored := newVolumeRunner(t, restore)
	(*stored)["/b/restore"] = good
	for r.Pass(context.Background()) {
	}
	if st := r.Statuses(); st[0].GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED {
		t.Fatalf("restore %v", st)
	}
	// The workload is stopped, the helper empties the volumes in the
	// backup and unpacks it, then the workload starts again.
	cfg := d.created[0]
	if cfg.HostConfig.Mounts[0].ReadOnly || !slices.Equal(cfg.Cmd[len(cfg.Cmd)-1:], []string{"content"}) || !strings.Contains(cfg.Cmd[2], "tar -xzf") {
		t.Fatalf("helper %+v", cfg)
	}
	if !bytes.Equal(d.copied["h1://"+restoreFile], good) {
		t.Fatalf("copied %v", d.copied)
	}
	if !slices.Equal(d.started, []string{"h1", "c1"}) || !slices.Equal(d.removed, []string{"h1"}) {
		t.Fatalf("started %v removed %v", d.started, d.removed)
	}
	if _, paused := d.pauses.Paused("shop-db"); paused {
		t.Fatal("still paused")
	}

	// Archives that reach outside the volumes, or into ones the service no
	// longer has, are refused before anything stops.
	for name, archive := range map[string][]byte{
		"outside":     tarOf(t, true, entry{name: "../etc/passwd", body: "x"}),
		"absolute":    tarOf(t, true, entry{name: "/etc/passwd", body: "x"}),
		"link":        tarOf(t, true, entry{name: "content/x", link: "../../etc/passwd"}),
		"other":       tarOf(t, true, entry{name: "cache/a", body: "x"}),
		"not gzipped": tarOf(t, false, entry{name: "content/a", body: "x"}),
	} {
		r, d, stored := newVolumeRunner(t, restore)
		(*stored)["/b/restore"] = archive
		for r.Pass(context.Background()) {
		}
		if st := r.Statuses(); st[0].GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || len(d.created) != 0 || len(d.started) != 0 {
			t.Fatalf("%s: %v %v", name, st, d.started)
		}
	}

	// A failed unpack says why, and the workload still starts again.
	r, d, stored = newVolumeRunner(t, restore)
	(*stored)["/b/restore"] = good
	d.exit = 1
	for r.Pass(context.Background()) {
	}
	st := r.Statuses()
	if st[0].GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st[0].GetMessage(), "No space left on device") ||
		strings.Contains(st[0].GetMessage(), "2026-12-12T") || !slices.Equal(d.started, []string{"h1", "c1"}) {
		t.Fatalf("failed unpack %v %v", st, d.started)
	}
}

func TestVolumeJobWithoutVolumes(t *testing.T) {
	r, _, _ := newVolumeRunner(t, &agentv1.Backup{Workload: "shop-db", Number: 1, Engine: EngineVolumes,
		Volumes: []*agentv1.BackupVolume{{Name: "../x", Volume: "v"}}})
	for r.Pass(context.Background()) {
	}
	if st := r.Statuses(); st[0].GetState() != agentv1.BackupState_BACKUP_STATE_FAILED {
		t.Fatalf("%v", st)
	}
}
