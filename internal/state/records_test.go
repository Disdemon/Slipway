package state

import (
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestRecords(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	for _, p := range []string{"blog", "shop"} {
		if _, err := s.CreateProject(ctx, p, t0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.PutService(ctx, "blog", "", workload.Spec{Name: "app", Image: "app:1"}, ServiceOptions{}, t0); err != nil {
		t.Fatal(err)
	}
	for i, image := range []string{"web:1", "web:2"} {
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: image}, ServiceOptions{}, t0.Add(time.Duration(i+1)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	both := []string{"blog", "shop"}
	list, err := s.DeployRecords(ctx, RecordFilter{Projects: both})
	if err != nil || len(list) != 3 || list[0].Service != "web" || list[0].Number != 2 || list[0].Status != DeployPending ||
		list[1].Status != DeploySuperseded || list[2].Project != "blog" || list[2].Environment != DefaultEnvironment || list[2].ServiceID == "" {
		t.Fatalf("all: %+v %v", list, err)
	}
	for name, c := range map[string]struct {
		f    RecordFilter
		want int
	}{
		"one project":       {RecordFilter{Projects: []string{"shop"}}, 2},
		"no project":        {RecordFilter{}, 0},
		"a status":          {RecordFilter{Projects: both, Status: "pending"}, 2},
		"a word":            {RecordFilter{Projects: both, Query: "WE"}, 2},
		"not a pattern":     {RecordFilter{Projects: both, Query: "%"}, 0},
		"production":        {RecordFilter{Projects: both, Environment: DefaultEnvironment}, 3},
		"other than it":     {RecordFilter{Projects: both, Environment: "other"}, 0},
		"older than newest": {RecordFilter{Projects: both, Before: list[0].CreatedAt}, 2},
		"at most":           {RecordFilter{Projects: both, Limit: 1}, 1},
	} {
		if got, err := s.DeployRecords(ctx, c.f); err != nil || len(got) != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}

	// A build that made no deploy is one of them, too.
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	git, _, err := s.PutService(ctx, "blog", "", workload.Spec{Name: "site"}, ServiceOptions{Git: &GitSource{Repository: "https://github.com/acme/site", Branch: "main"}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.QueueBuild(ctx, git.ID, BuildRequest{Commit: sha1, Trigger: TriggerManual, Title: "Fix the header"}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.DeployRecords(ctx, RecordFilter{Projects: both, Query: "header", Status: "pending"}); err != nil || len(got) != 1 ||
		got[0].Build != 1 || got[0].Number != 0 || got[0].BuildStatus == "" || got[0].CommitTitle != "Fix the header" {
		t.Errorf("a build: %+v %v", got, err)
	}

	// Backups.
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres", Backup: "daily", Keep: 5}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); err != nil {
		t.Fatal(err)
	}
	for i, st := range []BackupStatus{BackupSucceeded, BackupSucceeded, BackupFailed} {
		at := t0.Add(time.Duration(i) * time.Hour)
		if _, _, err := s.QueueBackup(ctx, "shop", "", "db", BackupRequest{Kind: KindBackup}, at); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateBackup(ctx, "n1", "shop-db", i+1, BackupUpdate{Status: BackupRunning}, at); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateBackup(ctx, "n1", "shop-db", i+1, BackupUpdate{Status: st, Size: 7}, at.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	backups, err := s.BackupRecords(ctx, RecordFilter{Projects: both, Kind: KindBackup, Query: "db"})
	if err != nil || len(backups) != 3 || backups[0].Number != 3 || backups[0].Service != "db" || backups[2].Size != 7 {
		t.Fatalf("backups: %+v %v", backups, err)
	}
	if got, err := s.BackupRecords(ctx, RecordFilter{Projects: []string{"blog"}}); err != nil || len(got) != 0 {
		t.Errorf("another project's: %+v %v", got, err)
	}
	newest, err := s.NewestBackups(ctx, both)
	if err != nil || len(newest) != 2 || newest[0].Number+newest[1].Number != 5 {
		t.Errorf("newest: %+v %v", newest, err)
	}
	if got, err := s.NewestBackups(ctx, []string{"blog"}); err != nil || len(got) != 0 {
		t.Errorf("another project's newest: %+v %v", got, err)
	}
}
