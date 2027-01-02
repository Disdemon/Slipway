package state

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGitHubApp(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	if _, err := s.GitHubApp(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no app yet: %v", err)
	}
	app := GitHubApp{AppID: 77, Slug: "dokforge", Name: "DokForge", HTMLURL: "https://github.com/apps/dokforge", Owner: "acme",
		ClientID: "Iv1", ClientSecret: "cs", PrivateKey: "pem", WebhookSecret: "wh", CreatedAt: now}
	if err := s.SaveGitHubApp(ctx, app); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveGitHubApp(ctx, app); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second app: %v", err)
	}
	if got, err := s.GitHubApp(ctx); err != nil || got.PrivateKey != "pem" || got.WebhookSecret != "wh" || !got.CreatedAt.Equal(now) {
		t.Fatalf("app %+v %v", got, err)
	}

	// One installation per account, found without regard to case; a
	// suspended one does not count.
	if err := s.SaveInstallation(ctx, Installation{ID: 5, Account: "Acme", AccountType: "Organization", RepositorySelection: "all", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if in, err := s.InstallationFor(ctx, "acme"); err != nil || in.ID != 5 {
		t.Fatalf("installation %+v %v", in, err)
	}
	if err := s.SaveInstallation(ctx, Installation{ID: 6, Account: "acme", AccountType: "Organization", RepositorySelection: "selected", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ListInstallations(ctx); err != nil || len(list) != 1 || list[0].ID != 6 {
		t.Fatalf("a reinstall replaces the old installation: %+v %v", list, err)
	}
	if err := s.SaveInstallation(ctx, Installation{ID: 6, Account: "acme", Suspended: true, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InstallationFor(ctx, "ACME"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("suspended: %v", err)
	}
	if err := s.SaveInstallation(ctx, Installation{ID: 7, CreatedAt: now}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no account: %v", err)
	}

	if err := s.DeleteGitHubApp(ctx); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ListInstallations(ctx); err != nil || len(list) != 0 {
		t.Fatalf("installations outlive the app: %+v %v", list, err)
	}
	if _, err := s.GitHubApp(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after deleting: %v", err)
	}
}
