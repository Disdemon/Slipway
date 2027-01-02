package backup

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// cutOff is a server whose agent stops, as told, while a helper unpacks.
type cutOff struct {
	*fakeVolumeDocker
	unpacking func()
}

func (d *cutOff) WaitContainer(ctx context.Context, id string) (int, error) {
	if d.unpacking != nil {
		d.unpacking()
		return 0, ctx.Err()
	}
	return d.fakeVolumeDocker.WaitContainer(ctx, id)
}

// A service never starts on files that a restore left half there because the
// agent started again: the next agent keeps it stopped and restores again.
func TestVolumeRestoreInterrupted(t *testing.T) {
	restore := volumeJob(2, agentv1.BackupKind_BACKUP_KIND_RESTORE, false)
	begin := func(t *testing.T) (*Runner, *cutOff) {
		t.Helper()
		r, v, stored := newVolumeRunner(t, restore)
		v.sharing = true
		(*stored)["/b/restore"] = tarOf(t, true, entry{name: "content/", dir: true})
		ctx, stop := context.WithCancel(context.Background())
		d := &cutOff{fakeVolumeDocker: v, unpacking: stop}
		r.Docker, r.TempDir = d, t.TempDir()
		r.Pass(ctx)
		if slices.Contains(d.started, "c1") || slices.Contains(d.started, "c2") {
			t.Fatalf("started %v on half the files", d.started)
		}
		d.unpacking, d.started = nil, nil
		// The next agent, which knows only what is in the file.
		next := &Runner{Docker: d, Current: r.Current, Changed: r.Changed, URL: r.URL, HTTP: r.HTTP, TempDir: r.TempDir,
			Pauses: &reconcile.Pauses{}, Log: r.Log}
		d.pauses = next.Pauses
		next.Clean()
		next.HoldCopies()
		return next, d
	}
	held := func(r *Runner) (out []string) {
		for _, w := range []string{"shop-db", "shop-worker"} {
			if why, on := r.Pauses.Paused(w); on && why == "stopped to restore backup #2" {
				out = append(out, w)
			}
		}
		return out
	}
	ctx := context.Background()

	r, _ := begin(t)
	// Until dokd can be reached nothing starts, and nothing fails.
	up := false
	r.Connected = func() bool { return up }
	r.settleCopies(ctx)
	if r.Pass(ctx) || len(held(r)) != 2 || r.Statuses()[0].GetState() != agentv1.BackupState_BACKUP_STATE_QUEUED {
		t.Fatalf("held %v, %v", held(r), r.Statuses())
	}
	up = true
	r.settleCopies(ctx)
	r.Pass(ctx)
	if st := r.Statuses()[0]; st.GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED || len(held(r)) != 0 {
		t.Fatalf("%v, held %v", st, held(r))
	}
	r.HoldCopies()
	if len(held(r)) != 0 {
		t.Fatal("still held after it was restored")
	}

	// When it cannot be restored again, someone hears what state it is in.
	r, _ = begin(t)
	r.URL = func(context.Context, string, uint64) (string, error) { return "", os.ErrDeadlineExceeded }
	r.Pass(ctx)
	if st := r.Statuses()[0]; st.GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st.GetMessage(), "only partly restored") {
		t.Fatalf("%v", st)
	}

	// dokd gave it up: the services are let go.
	r, _ = begin(t)
	r.Current = func() *agentv1.DesiredState { return &agentv1.DesiredState{} }
	r.settleCopies(ctx)
	if len(held(r)) != 0 {
		t.Fatalf("held %v for a restore that is gone", held(r))
	}
}

func TestClean(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"dokforge-backup-1", "dokforge-wal-2.gz", "copies.json", "reached.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("[]"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	(&Runner{TempDir: dir}).Clean()
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(left) != 2 || filepath.Base(left[0]) != "copies.json" {
		t.Fatalf("left %v", left)
	}
}
