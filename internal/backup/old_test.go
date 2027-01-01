package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// tree are the files in a folder by their paths.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCopyOldScript(t *testing.T) {
	before := map[string]string{"0/mine.txt": "mine", "0/sub/a": "mine", "1/.env": "mine"}
	old := map[string]string{"0/a b.txt": "theirs", "0/sub/a": "theirs", "1/.env": "theirs", "1/deep/er/x": "theirs"}
	for _, sh := range shells(t) {
		t.Run(sh, func(t *testing.T) {
			// run does what it is told with the folders as given, and with a
			// tool of that name that does something else first.
			run := func(do string, here map[string]string, tool, script string) (int, string, map[string]string) {
				t.Helper()
				dir := t.TempDir()
				put := func(name, content string, mode os.FileMode) {
					t.Helper()
					p := filepath.Join(dir, filepath.FromSlash(name))
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(p, []byte(content), mode); err != nil {
						t.Fatal(err)
					}
				}
				for _, d := range []string{"new/0", "new/1", "old/0", "old/1"} {
					if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				for n, c := range old {
					put("old/"+n, c, 0o644)
				}
				for n, c := range here {
					put("new/"+n, c, 0o644)
				}
				put("bin/df", "#!/bin/sh\necho head; echo x 100000000 0 50000000 0% /\n", 0o755)
				if tool != "" {
					put("bin/"+tool, "#!/bin/sh\n"+script+"\n", 0o755)
				}
				c := exec.Command(sh, "-c", `cd "$1" && B=$(pwd) && export B PATH="$B/bin:$PATH" && shift && exec "$@" "$B/old" "$B/new"`, "sh", dir, sh, "-c", copyOld, "sh", do)
				out, err := c.CombinedOutput()
				if c.ProcessState == nil {
					t.Fatal(err)
				}
				return c.ProcessState.ExitCode(), string(out), tree(t, filepath.Join(dir, "new"))
			}
			check := func(what string, code, want int, out string, got, files map[string]string) {
				t.Helper()
				if code != want || !maps.Equal(got, files) {
					t.Errorf("%s: exit %d with %v:\n%s", what, code, got, out)
				}
			}
			code, out, got := run("copy", before, "", "")
			check("a copy", code, 0, out, got, old)
			theirs := old
			old = nil
			code, out, got = run("copy", before, "", "")
			check("nothing there", code, oldEmpty, out, got, before)
			old = theirs
			code, out, got = run("copy", before, "df", "echo head; echo x 10000000 0 2097000 0% /")
			check("no room", code, oldNoRoom, out, got, before)
			if notes, _ := CopySaid(out); len(notes) != 1 || !strings.Contains(notes[0], "2.0 GB of it has to stay free") {
				t.Errorf("no room said %q", out)
			}
			code, out, got = run("copy", before, "cp", `case $* in *old/1*) echo "vanished" >&2; exit 1 ;; esac; PATH=${PATH#*:}; exec cp "$@"`)
			check("files that cannot be read", code, oldUndone, out, got, before)

			// Interrupted while it copied: some are there, and no mark says
			// that all of them are.
			half := maps.Clone(before)
			half["0/.dokforge-copy/new/a b.txt"], half["0/.dokforge-copy/ready"], half["1/.dokforge-copy/new/.env"] = "theirs", "", "th"
			code, out, got = run("settle", half, "", "")
			check("half copied", code, oldUndone, out, got, before)

			// Interrupted between the two volumes' change of places.
			swapped := map[string]string{"1/.env": "mine", "1/.dokforge-copy/ready": "", "1/.dokforge-copy/new/.env": "theirs", "1/.dokforge-copy/new/deep/er/x": "theirs"}
			for n, c := range old {
				if strings.HasPrefix(n, "0/") {
					swapped[n] = c
				}
			}
			code, out, got = run("settle", swapped, "", "")
			check("half changed places", code, 0, out, got, old)
			// And within one: part of the new ones are in, and out says the
			// old ones all left.
			delete(swapped, "1/.env")
			delete(swapped, "1/.dokforge-copy/new/.env")
			swapped["1/.env"], swapped["1/.dokforge-copy/out"], swapped["1/.dokforge-copy/before/.env"] = "theirs", "", "mine"
			code, out, got = run("settle", swapped, "", "")
			check("half in", code, 0, out, got, old)

			code, out, got = run("settle", before, "", "")
			check("nothing to settle", code, oldNone, out, got, before)
		})
	}
}

// oldDocker is a server whose copies end as told.
type oldDocker struct {
	*fakeVolumeDocker
	left    []docker.Container // of earlier copies
	codes   []int
	logs    string
	volumes []docker.Volume
}

func (d *oldDocker) ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error) {
	if labels[LabelOldCopy] != "" {
		return d.left, nil
	}
	if labels[reconcile.LabelWorkload] == "shop-db" {
		return []docker.Container{{ID: "c1", State: "running", Labels: map[string]string{reconcile.LabelWorkload: "shop-db"}}}, nil
	}
	return d.fakeVolumeDocker.ListContainers(ctx, labels)
}

func (d *oldDocker) WaitContainer(context.Context, string) (int, error) {
	code := d.codes[0]
	d.codes = d.codes[1:]
	return code, nil
}

func (d *oldDocker) Logs(context.Context, string, docker.LogOptions) (string, error) {
	return d.logs, nil
}

func (d *oldDocker) ListVolumes(context.Context, map[string]string) ([]docker.Volume, error) {
	return d.volumes, nil
}

func newOldRunner(t *testing.T, codes ...int) (*Runner, *oldDocker) {
	r, v, _ := newVolumeRunner(t)
	d := &oldDocker{fakeVolumeDocker: v, codes: codes, volumes: []docker.Volume{{Name: "dokforge-shop-content"}, {Name: "theirs"}}}
	r.Docker, r.TempDir = d, t.TempDir()
	return r, d
}

var oldFolders = []OldFolder{{From: docker.Mount{Type: "volume", Source: "theirs"}, Volume: "dokforge-shop-content"}}

func TestCopyOld(t *testing.T) {
	ctx := context.Background()
	held := func(r *Runner) bool { _, on := r.Pauses.Paused("shop-db"); return on }

	r, d := newOldRunner(t, 0)
	d.left = []docker.Container{{ID: "left", State: "running"}}
	if err := r.CopyOld(ctx, "shop-db", oldFolders, ""); err != nil {
		t.Fatal(err)
	}
	if m := d.created[0].HostConfig.Mounts; len(m) != 2 || !m[0].ReadOnly || m[0].Source != "theirs" || m[1].Target != "/new/0" {
		t.Errorf("mounts %+v", m)
	}
	if !slices.Equal(d.removed, []string{"left", "h1"}) || !slices.Equal(d.started, []string{"h1", "c1"}) || held(r) {
		t.Errorf("removed %v, started %v", d.removed, d.started)
	}

	for code, want := range map[int]string{oldNoRoom: "needs about 3.0 GB", oldUndone: "Nothing here changed"} {
		r, d = newOldRunner(t, code)
		d.logs = "2026-12-12T10:00:00.000Z dokforge-copy: room 3145728 4194304 2097152\n"
		if err := r.CopyOld(ctx, "shop-db", oldFolders, ""); err == nil || !strings.Contains(err.Error(), want) || held(r) || !slices.Contains(d.started, "c1") {
			t.Errorf("%d: %v, started %v", code, err, d.started)
		}
	}

	// Nothing to copy leaves what is here as it is.
	r, d = newOldRunner(t, oldEmpty)
	if err := r.CopyOld(ctx, "shop-db", oldFolders, ""); !errors.Is(err, ErrOldEmpty) || held(r) {
		t.Errorf("without a file: %v", err)
	}
	r, d = newOldRunner(t)
	d.volumes = d.volumes[:1]
	if err := r.CopyOld(ctx, "shop-db", oldFolders, ""); err == nil || !strings.Contains(err.Error(), "theirs is no longer on this server") || len(d.created) != 0 || held(r) {
		t.Errorf("a volume that is gone: %v, created %v", err, d.created)
	}

	// Two do not stop the same one.
	r, _ = newOldRunner(t)
	r.Pauses.Pause("shop-db", "stopped for backup #3")
	if err := r.CopyOld(ctx, "shop-db", oldFolders, ""); err == nil || !strings.Contains(err.Error(), "backup #3") || !held(r) {
		t.Errorf("beside a backup: %v", err)
	}
}

// A workload never starts on files that are half there.
func TestCopyOldInterrupted(t *testing.T) {
	ctx := context.Background()
	held := func(r *Runner) bool { _, on := r.Pauses.Paused("shop-db"); return on }

	r, d := newOldRunner(t, 137, 137, 0)
	if err := r.CopyOld(ctx, "shop-db", oldFolders, "a note"); err == nil || !held(r) || slices.Contains(d.started, "c1") {
		t.Fatalf("%v, started %v", err, d.started)
	}
	// The agent starts again, and the copy's container still runs.
	again := &Runner{Docker: d, TempDir: r.TempDir, Pauses: &reconcile.Pauses{}, Log: r.Log}
	d.left = []docker.Container{{ID: "left", State: "running"}}
	again.HoldCopies()
	if !held(again) || again.OldCopy("shop-db").State != "running" {
		t.Fatalf("not held: %+v", again.OldCopy("shop-db"))
	}
	again.settleCopies(ctx)
	if c := again.OldCopy("shop-db"); !held(again) || c.State != "failed" || !strings.Contains(c.Message, "stays stopped") || !slices.Contains(d.removed, "left") {
		t.Fatalf("held %v, %+v, removed %v", held(again), c, d.removed)
	}
	again.settleCopies(ctx)
	if c := again.OldCopy("shop-db"); held(again) || c != (OldCopy{State: "succeeded", Message: "a note"}) {
		t.Fatalf("held %v, %+v", held(again), c)
	}
	if n := len(d.created); n != 3 || d.created[2].Cmd[4] != "settle" || len(d.created[2].HostConfig.Mounts) != 1 {
		t.Errorf("%d containers, %+v", n, d.created)
	}
	again.settleCopies(ctx)
	if len(d.created) != 3 {
		t.Error("it is settled twice")
	}

	for name, c := range map[string]struct {
		codes   []int
		volumes []docker.Volume
		want    string
	}{
		"undone":         {[]int{oldUndone}, d.volumes, "Nothing here changed"},
		"no volume left": {nil, nil, "was deleted"},
	} {
		r, d := newOldRunner(t, c.codes...)
		d.volumes = c.volumes
		raw, _ := json.Marshal([]oldJob{{Workload: "shop-db", Held: []string{"shop-db"}, Volumes: []string{"dokforge-shop-content"}}})
		if err := os.WriteFile(r.oldJobsFile(), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		r.HoldCopies()
		r.settleCopies(ctx)
		if got := r.OldCopy("shop-db"); held(r) || got.State != "failed" || !strings.Contains(got.Message, c.want) {
			t.Errorf("%s: held %v, %+v", name, held(r), got)
		}
	}
}
