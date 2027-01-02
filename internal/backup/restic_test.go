package backup

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// fakeRestic answers restic commands. Each backup makes the next snapshot,
// s1, s2 and so on, with the errors and exit code set for it.
type fakeRestic struct {
	d       *fakeVolumeDocker
	ran     []string
	backups int
	errors  map[int]string
}

func (f *fakeRestic) Run(_ context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	line := args[0]
	_, paused := f.d.pauses.Paused("shop-db")
	switch args[0] {
	case "forget":
		line = strings.Join(args, " ")
	case "backup":
		f.backups++
		if paused {
			line += " stopped"
		}
		f.ran = append(f.ran, line)
		fmt.Fprintf(stdout, `{"message_type":"status"}`+"\n"+
			`{"message_type":"summary","snapshot_id":"s%d","total_bytes_processed":10,"data_added_packed":%d}`+"\n", f.backups, f.backups)
		if msg := f.errors[f.backups]; msg != "" {
			fmt.Fprintf(stderr, `{"message_type":"error","error":{"message":%q},"item":"/volumes/content/a"}`+"\n", msg)
			return 3, nil
		}
		return 0, nil
	}
	f.ran = append(f.ran, line)
	return 0, nil
}

func (f *fakeRestic) Close() {}

func resticRun(t *testing.T, stop bool, errs map[int]string) (*fakeRestic, *agentv1.BackupStatus) {
	t.Helper()
	job := volumeJob(1, agentv1.BackupKind_BACKUP_KIND_BACKUP, stop)
	job.Restic = true
	r, d, _ := newVolumeRunner(t, job)
	f := &fakeRestic{d: d, errors: errs}
	r.ResticDir = t.TempDir()
	r.OpenRestic = func(context.Context, ResticSpec) (ResticShell, error) { return f, nil }
	r.Restic = func(context.Context, *agentv1.ResticJobRequest) (*agentv1.ResticJobResponse, error) {
		return &agentv1.ResticJobResponse{Password: "p", Repository: "svc_1"}, nil
	}
	r.Object = func(context.Context, *agentv1.BackupObjectRequest) (*agentv1.BackupObjectResponse, error) {
		return &agentv1.BackupObjectResponse{Exists: true}, nil
	}
	for r.Pass(context.Background()) {
	}
	return f, r.Statuses()[0]
}

// TestResticStop checks that a stopped backup copies while the service runs,
// then again while it is stopped, and keeps only the second snapshot.
func TestResticStop(t *testing.T) {
	// What could not be read in the first pass is read by the second.
	f, st := resticRun(t, true, map[int]string{1: "input/output error"})
	want := []string{"unlock", "backup", "backup stopped", "forget s1"}
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED || st.GetSnapshot() != "s2" || st.GetAdded() != 3 || !slices.Equal(f.ran, want) {
		t.Fatalf("%v, ran %v", st, f.ran)
	}
	if _, paused := f.d.pauses.Paused("shop-db"); paused || !slices.Contains(f.d.started, "c1") {
		t.Fatal("not running again")
	}
	f, st = resticRun(t, true, map[int]string{2: "permission denied"})
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st.GetMessage(), "volumes/content/a: permission denied") ||
		!slices.Equal(f.ran[len(f.ran)-2:], []string{"forget s1", "forget s2"}) {
		t.Fatalf("%v, ran %v", st, f.ran)
	}
}

// TestResticUnreadable checks that a file that went while a live copy ran is
// only noted, and that any other unread file fails the backup.
func TestResticUnreadable(t *testing.T) {
	_, st := resticRun(t, false, map[int]string{1: "lstat a: no such file or directory"})
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED || st.GetSnapshot() != "s1" || !strings.Contains(st.GetMessage(), "disappeared") {
		t.Fatalf("%v", st)
	}
	f, st := resticRun(t, false, map[int]string{1: "permission denied"})
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st.GetMessage(), "could not be read") ||
		!slices.Contains(f.ran, "forget s1") {
		t.Fatalf("%v, ran %v", st, f.ran)
	}
}
