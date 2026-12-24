package state

import (
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/workload"
)

// TestRepositoryPlace proves that a service's repository stays where it is,
// and that a slipd that lost its record starts another in a new place, not
// one it has no password for.
func TestRepositoryPlace(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if err := s.SetNodeRestic(ctx, "n1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "app", Image: "ghost",
		Volumes: []workload.Volume{{Name: "content", Path: "/content"}}}, ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	queue := func() (Backup, string) {
		t.Helper()
		b, _, err := s.QueueBackup(ctx, "shop", "", "app", BackupRequest{Kind: KindBackup}, t0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateBackup(ctx, "n1", "shop-app", b.Number, BackupUpdate{Status: BackupSucceeded, Snapshot: "x"}, t0); err != nil {
			t.Fatal(err)
		}
		repo, password, err := s.RepositoryPassword(ctx, b.ServiceID)
		if err != nil || repo.Key != b.Key || len(password) != 64 {
			t.Fatalf("%+v, a password of %d: %v", repo, len(password), err)
		}
		return b, password
	}
	first, password := queue()
	if !strings.HasPrefix(first.Key, "restic/"+first.ServiceID+"-") {
		t.Fatalf("the repository is at %s", first.Key)
	}
	if second, same := queue(); second.Key != first.Key || same != password {
		t.Fatalf("the repository moved from %s to %s", first.Key, second.Key)
	}
	if _, err := s.pool.Exec(ctx, "DELETE FROM backup_repositories"); err != nil {
		t.Fatal(err)
	}
	if third, other := queue(); third.Key == first.Key || other == password {
		t.Fatalf("a repository slipd does not know is used again: %s", third.Key)
	}
}
