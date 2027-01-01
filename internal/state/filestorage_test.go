package state

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

// TestFileStorage makes file storage, connects an app to it, and does with it
// what differs from a database: domains, backups of its volume, no drills and
// no public port.
func TestFileStorage(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}

	made, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "files"}, ServiceOptions{Database: &Database{Engine: EngineGarage, Backup: "daily"}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if made.Spec.Image != DefaultStorageImage || !made.Database.KeepsFiles() || made.Spec.Volumes[0].Path != "/var/lib/garage" {
		t.Fatalf("made %+v", made.Spec)
	}
	if secret := made.Secrets["GARAGE_RPC_SECRET"]; !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(secret) {
		t.Error("the RPC secret is not 32 bytes in hex")
	}

	w := made.Workload()
	if len(w.Files) != 1 || w.Files[0].Path != "/etc/garage.toml" {
		t.Fatalf("files %+v", w.Files)
	}
	config := w.Env[w.Files[0].Variable]
	if !strings.Contains(config, `root_domain = ".files.shop.internal"`) || strings.Contains(config, "%!") {
		t.Errorf("config:\n%s", config)
	}
	for _, k := range made.Database.Secrets() {
		if strings.Contains(config, made.Secrets[k]) {
			t.Errorf("%s is in the config file", k)
		}
	}
	if got := made.Database.Subdomains(w.Env); !slices.Equal(got, []string{"files"}) {
		t.Errorf("subdomains %v", got)
	}
	if got := made.Database.Subdomains(map[string]string{"GARAGE_DEFAULT_BUCKET": "Not a host"}); got != nil {
		t.Errorf("subdomains %v", got)
	}

	// An app gets all it needs by reference.
	env := map[string]string{}
	for _, k := range made.Database.ConnectVars() {
		env[k] = "${{files." + k + "}}"
	}
	web, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx:1.27", Env: env}, ServiceOptions{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	got := web.Workload().Env
	for k, want := range map[string]string{
		"AWS_ENDPOINT_URL_S3": "http://files.shop.internal:3900", "AWS_REGION": "us-east-1", "S3_BUCKET": "files",
		"AWS_ACCESS_KEY_ID": made.Secrets["GARAGE_DEFAULT_ACCESS_KEY"], "AWS_SECRET_ACCESS_KEY": made.Secrets["GARAGE_DEFAULT_SECRET_KEY"],
	} {
		if got[k] != want || want == "" {
			t.Errorf("web's %s is not what the storage gives", k)
		}
	}

	// A domain leads to the port it listens on.
	withDomain, _, err := s.SetServiceDomain(ctx, "shop", "", "files", Domain{Host: "files.example.com"}, t0)
	if err != nil || len(withDomain.Domains) != 1 || withDomain.Domains[0].Port != 3900 {
		t.Fatalf("domains %+v, %v", withDomain.Domains, err)
	}
	if _, _, err := s.SetPublicAccess(ctx, "shop", "", "files", true, nil, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a public port: %v", err)
	}
	if _, _, err := s.SetFile(ctx, "shop", "", "files", FileChange{}, t0); err == nil {
		t.Error("it took another config file")
	}

	// Its backups are of its volume, made while it is stopped, and there is
	// nothing to drill.
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "s"}, t0); err != nil {
		t.Fatal(err)
	}
	if due, err := s.DueBackups(ctx, t0); err != nil || len(due) != 1 || due[0].Name != "files" {
		t.Fatalf("due %+v, %v", due, err)
	}
	b, _, err := s.QueueBackup(ctx, "shop", "", "files", BackupRequest{Kind: KindBackup, Trigger: BackupSchedule}, t0)
	if err != nil || b.Engine != EngineVolumes {
		t.Fatalf("backup %+v, %v", b, err)
	}
	if jobs, err := s.ActiveBackups(ctx, "n1"); err != nil || len(jobs) != 1 || !jobs[0].Stop {
		t.Fatalf("jobs %+v, %v", jobs, err)
	}
	if due, err := s.DueDrills(ctx, t0); err != nil || len(due) != 0 {
		t.Errorf("drills %+v, %v", due, err)
	}

	// The version stays within its major one, and names a release.
	for _, version := range []string{"3.0.0", "2", "2.6.0-alpine"} {
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "files"}, ServiceOptions{Database: &Database{Engine: EngineGarage, Version: version}}, t0); err == nil {
			t.Errorf("version %s was taken", version)
		}
	}

	// A copy of the environment gets storage of its own.
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", "production", t0); err != nil {
		t.Fatal(err)
	}
	other, err := s.GetService(ctx, "shop", "staging", "files")
	if err != nil {
		t.Fatal(err)
	}
	if other.Secrets["GARAGE_DEFAULT_SECRET_KEY"] == made.Secrets["GARAGE_DEFAULT_SECRET_KEY"] || len(other.Domains) != 0 {
		t.Error("the copy has the first one's key or domain")
	}
	if config := other.Workload().Env["GARAGE_CONFIG"]; !strings.Contains(config, `".files.staging.shop.internal"`) {
		t.Errorf("the copy's config:\n%s", config)
	}
}
