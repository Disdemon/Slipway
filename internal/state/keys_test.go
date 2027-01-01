package state

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/seal"
	"github.com/Disdemon/DokForge/internal/workload"
)

// dump is every row of the tables that hold secrets, as text.
func dump(t *testing.T, s *PostgresStore) string {
	t.Helper()
	var out strings.Builder
	for _, table := range []string{"services", "github_app", "backup_storage", "ai_settings", "smtp_settings", "alert_channels", "log_drains", "users"} {
		rows, err := s.pool.Query(ctx, "SELECT row_to_json(t)::text FROM "+table+" t")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			out.WriteString(row + "\n")
		}
		rows.Close()
	}
	return out.String()
}

func TestSecretsAtRest(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "node-a", t0)
	if _, _, err := s.SetBuilder(ctx, "node-a", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	token := "ghp_TOKENtoken"
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web"}, ServiceOptions{
		Git: &GitSource{Repository: "https://github.com/a/b.git", Branch: "main"}, GitToken: &token,
		InitialSecrets: map[string]string{"API_KEY": "SERVICEsecret"},
	}, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGitHubApp(ctx, GitHubApp{AppID: 77, Slug: "dokforge", Name: "DokForge", HTMLURL: "https://github.com/apps/dokforge",
		Owner: "acme", ClientID: "Iv1", ClientSecret: "CLIENTsecret", PrivateKey: "PRIVATEpem", WebhookSecret: "APPhook", CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "b", AccessKey: "a", SecretKey: "S3secret"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveAISettings(ctx, AISettings{APIKey: "sk-ant-AIkey"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSMTPSettings(ctx, SMTPSettings{Host: "smtp.example.com", Username: "apikey", Password: "SMTPpassword",
		From: "alerts@example.com"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAlertChannel(ctx, AlertChannel{Kind: ChannelDiscord, Name: "dev", URL: "https://discord.com/api/webhooks/1/DISCORDtoken"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateLogDrain(ctx, LogDrain{Name: "d", URL: "https://logs.example.com/in/DRAINtoken",
		Headers: map[string]string{"Authorization": "Bearer DRAINheader"}, Format: "ndjson", App: true}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveRegistryLogin(ctx, RegistryLogin{Address: "ghcr.io", Username: "bot", Password: "REGISTRYtoken"}, t0); err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser(ctx, User{Email: "owner@example.com", PasswordHash: "h", CreatedAt: t0}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableTOTP(ctx, u.ID, []byte("TOTPsecret"), 1, nil); err != nil {
		t.Fatal(err)
	}
	secrets := []string{token, "SERVICEsecret", "CLIENTsecret", "PRIVATEpem", "APPhook", "S3secret", "sk-ant-AIkey", "SMTPpassword", "DISCORDtoken",
		"DRAINtoken", "DRAINheader", "REGISTRYtoken",
		"TOTPsecret", "54f5545073656372657" /* hex of TOTPsecret */}

	// None of them is in the database as it is; each reads back.
	raw := dump(t, s)
	for _, v := range secrets {
		if strings.Contains(raw, v) {
			t.Errorf("%s is stored readable", v)
		}
	}
	check := func(s *PostgresStore) {
		t.Helper()
		svc, err := s.GetService(ctx, "shop", "", "web")
		if err != nil || svc.Secrets["API_KEY"] != "SERVICEsecret" || svc.Resolved["API_KEY"] != "SERVICEsecret" {
			t.Fatalf("service: %v %v", svc.Secrets, err)
		}
		if got, err := s.GitToken(ctx, svc.ID, svc.Git.Repository); err != nil || got != token {
			t.Errorf("git token %q, %v", got, err)
		}
		if id, secret, err := s.Webhook(ctx, svc.ID); err != nil || len(secret) != 64 {
			t.Errorf("webhook %q %q, %v", id, secret, err)
		} else if _, got, err := s.ServiceByWebhook(ctx, id); err != nil || got != secret {
			t.Errorf("service by webhook %q, %v", got, err)
		}
		if app, err := s.GitHubApp(ctx); err != nil || app.ClientSecret != "CLIENTsecret" || app.PrivateKey != "PRIVATEpem" || app.WebhookSecret != "APPhook" {
			t.Errorf("app %+v, %v", app, err)
		}
		if b, err := s.BackupStorage(ctx); err != nil || b.SecretKey != "S3secret" {
			t.Errorf("storage %+v, %v", b, err)
		}
		if a, err := s.AISettings(ctx); err != nil || a.APIKey != "sk-ant-AIkey" {
			t.Errorf("ai %+v, %v", a, err)
		}
		if m, err := s.SMTPSettings(ctx); err != nil || m.Password != "SMTPpassword" {
			t.Errorf("smtp %+v, %v", m, err)
		}
		if c, err := s.ListAlertChannels(ctx); err != nil || len(c) != 1 || !strings.HasSuffix(c[0].URL, "DISCORDtoken") {
			t.Errorf("channels %+v, %v", c, err)
		}
		if d, err := s.ListLogDrains(ctx); err != nil || len(d) != 1 || !strings.HasSuffix(d[0].URL, "DRAINtoken") ||
			d[0].Headers["Authorization"] != "Bearer DRAINheader" {
			t.Errorf("drains %+v, %v", d, err)
		}
		if l, err := s.RegistryLogins(ctx); err != nil || len(l) != 1 || l[0].Password != "REGISTRYtoken" {
			t.Errorf("registry sign-ins %+v, %v", l, err)
		}
		if u, err := s.UserByEmail(ctx, "owner@example.com"); err != nil || string(u.TOTPSecret) != "TOTPsecret" || !u.TOTP {
			t.Errorf("user %+v, %v", u, err)
		}
	}
	check(s)

	// Saving settings again with the secret left out keeps the stored one.
	if _, err := s.SaveAISettings(ctx, AISettings{Model: "claude-opus-5-5"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSMTPSettings(ctx, SMTPSettings{Host: "smtp.example.com", Username: "apikey", From: "alerts@example.com"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBackupStorage(ctx, BackupStorage{Endpoint: "https://s3.example.com", Bucket: "c", AccessKey: "a"}, t0); err != nil {
		t.Fatal(err)
	}
	check(s)

	// An install from before: its secrets are plain text, and one project
	// has no data key. Unlocking seals them, and they read the same.
	if _, err := s.pool.Exec(ctx, `UPDATE services SET secrets = '{"API_KEY":"SERVICEsecret"}', resolved_env = '{"API_KEY":"SERVICEsecret"}', git_token = $1`, token); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"UPDATE github_app SET client_secret = 'CLIENTsecret', private_key = 'PRIVATEpem', webhook_secret = 'APPhook'",
		"UPDATE ai_settings SET api_key = 'sk-ant-AIkey'", "UPDATE smtp_settings SET password = 'SMTPpassword'",
		"UPDATE backup_storage SET secret_key = 'S3secret'", "UPDATE alert_channels SET url = 'https://discord.com/api/webhooks/1/DISCORDtoken'",
		`UPDATE log_drains SET url = 'https://logs.example.com/in/DRAINtoken', headers = '{"Authorization":"Bearer DRAINheader"}'`,
		"UPDATE registry_logins SET password = 'REGISTRYtoken'",
		"UPDATE users SET totp_secret = 'TOTPsecret'::bytea",
		"INSERT INTO projects (id, name, created_at) VALUES ('prj_old', 'old', now())",
	} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	upgraded := &PostgresStore{pool: s.pool}
	n, err := upgraded.UnlockSecrets(ctx, testMaster, t0)
	if err != nil || n != 12 { // 10 settings, the TOTP secret and the service
		t.Fatalf("sealed %d, %v", n, err)
	}
	raw = dump(t, upgraded)
	for _, v := range secrets {
		if strings.Contains(raw, v) {
			t.Errorf("%s is still readable after unlocking", v)
		}
	}
	var keys int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM data_keys WHERE project_id = 'prj_old'").Scan(&keys); err != nil || keys != 1 {
		t.Errorf("the old project has %d data keys, %v", keys, err)
	}
	if n, err := (&PostgresStore{pool: s.pool}).UnlockSecrets(ctx, testMaster, t0); err != nil || n != 0 {
		t.Errorf("unlocking again sealed %d, %v", n, err)
	}
	check(upgraded)

	// Another master key opens nothing.
	other, _ := seal.NewKey()
	if _, err := (&PostgresStore{pool: s.pool}).UnlockSecrets(ctx, other, t0); !errors.Is(err, errWrongMaster) {
		t.Errorf("another master key: %v", err)
	}
	if id, err := s.MasterKeyID(ctx); err != nil || id != testMaster.ID() {
		t.Errorf("master key id %q, %v", id, err)
	}

	// Rotation wraps the data keys with the new master key only.
	if n, err := s.RotateMasterKey(ctx, other, testMaster); !errors.Is(err, errWrongMaster) || n != 0 {
		t.Errorf("rotate from the wrong key: %d, %v", n, err)
	}
	if n, err := s.RotateMasterKey(ctx, testMaster, other); err != nil || n < 3 {
		t.Fatalf("rotate: %d, %v", n, err)
	}
	if _, err := (&PostgresStore{pool: s.pool}).UnlockSecrets(ctx, testMaster, t0); !errors.Is(err, errWrongMaster) {
		t.Errorf("the old master key after rotating: %v", err)
	}
	rotated := &PostgresStore{pool: s.pool}
	if _, err := rotated.UnlockSecrets(ctx, other, t0); err != nil {
		t.Fatal(err)
	}
	check(rotated)

	// A deleted project's key goes with it.
	if err := deleteProject(rotated, "old", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM data_keys WHERE project_id = 'prj_old'").Scan(&keys); err != nil || keys != 0 {
		t.Errorf("the deleted project has %d data keys, %v", keys, err)
	}

	// A store not unlocked cannot read or write secrets.
	locked := &PostgresStore{pool: s.pool}
	if _, err := locked.AISettings(ctx); !errors.Is(err, ErrNoMasterKey) {
		t.Errorf("locked store: %v", err)
	}

	// Only one process serves at a time.
	lock, ok, err := s.HoldServingLock(ctx)
	if err != nil || !ok {
		t.Fatalf("serving lock: %v %v", ok, err)
	}
	other2, err := Open(ctx, s.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other2.Close()
	if _, ok, err := other2.HoldServingLock(ctx); ok || err != nil {
		t.Errorf("a second process took the serving lock: %v", err)
	}
	lock.Release()
	if r, ok, err := other2.HoldServingLock(ctx); !ok || err != nil {
		t.Errorf("after release: %v", err)
	} else {
		r.Release()
	}
}

// Postgres forgets dokd's lock when it restarts, and with it that dokd runs.
func TestServingLockIsTakenAgain(t *testing.T) {
	s := openStore(t)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	lock, ok, err := s.HoldServingLock(ctx)
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	defer lock.Release()
	other, err := Open(ctx, s.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	// cut ends the connection that holds the lock, as a restart does.
	cut := func() {
		t.Helper()
		pid := lock.conn.Conn().PgConn().PID()
		if _, err := other.pool.Exec(ctx, "SELECT pg_terminate_backend($1)", int32(pid)); err != nil {
			t.Fatal(err)
		}
		for i := 0; ; i++ {
			l, ok, err := other.HoldServingLock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				l.Release()
				return
			}
			if i > 200 {
				t.Fatal("the lock was not lost")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	cut()
	// The look that finds it out takes it again.
	if err := lock.check(ctx, quiet); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := other.HoldServingLock(ctx); ok || err != nil {
		t.Fatalf("keys rotate would not notice dokd: %v %v", ok, err)
	}
	// While somebody else has it dokd goes on, and takes it after that.
	cut()
	rotation, ok, err := other.HoldServingLock(ctx)
	if err != nil || !ok {
		t.Fatalf("after the cut: %v %v", ok, err)
	}
	if err := lock.check(ctx, quiet); err != nil || lock.conn != nil {
		t.Fatalf("while it is held: %v, holds it: %v", err, lock.conn != nil)
	}
	next, err := seal.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.RotateMasterKey(ctx, s.keys.master, next); err != nil {
		t.Fatal(err)
	}
	// Nothing is sealed with the key that is no more, whichever comes first.
	if _, err := s.CreateProject(ctx, "late", t0); !errors.Is(err, ErrMasterKeyChanged) {
		t.Errorf("a project after the rotation: %v", err)
	}
	if id, err := s.MasterKeyID(ctx); err != nil || id != next.ID() {
		t.Errorf("the data keys are of %q, %v", id, err)
	}
	rotation.Release()
	if err := lock.Watch(ctx, time.Millisecond, quiet); !errors.Is(err, ErrMasterKeyChanged) {
		t.Errorf("watch: %v", err)
	}
}
