package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// GitHubApp is the GitHub App DokForge made from a manifest. See
// docs/adr/0011-github-app.md. The client secret, private key and webhook
// secret never leave dokd.
type GitHubApp struct {
	AppID         int64     `json:"app_id"`
	Slug          string    `json:"slug"`
	Name          string    `json:"name"`
	HTMLURL       string    `json:"html_url"`
	Owner         string    `json:"owner"`
	ClientID      string    `json:"-"`
	ClientSecret  string    `json:"-"`
	PrivateKey    string    `json:"-"`
	WebhookSecret string    `json:"-"`
	CreatedAt     time.Time `json:"created_at"`
}

// Installation is an installation of the GitHub App on a user or
// organization.
type Installation struct {
	ID                  int64     `json:"id"`
	Account             string    `json:"account"`
	AccountType         string    `json:"account_type"`
	RepositorySelection string    `json:"repository_selection"`
	Suspended           bool      `json:"suspended,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

// appCovers is true, in a query over services s, when the GitHub App is
// installed, and not suspended, on the account that owns the service's
// github.com repository.
const appCovers = `EXISTS (SELECT 1 FROM github_installations gi
	WHERE NOT gi.suspended AND lower(gi.account) = lower(substring(s.git->>'repository' from '^https://github\.com/([^/]+)/')))`

// GitHubApp implements Store.
func (s *PostgresStore) GitHubApp(ctx context.Context) (GitHubApp, error) {
	var a GitHubApp
	err := s.pool.QueryRow(ctx,
		`SELECT app_id, slug, name, html_url, owner, client_id, client_secret, private_key, webhook_secret, created_at
		 FROM github_app`).Scan(&a.AppID, &a.Slug, &a.Name, &a.HTMLURL, &a.Owner, &a.ClientID, &a.ClientSecret,
		&a.PrivateKey, &a.WebhookSecret, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, kindError(ErrNotFound, errors.New("DokForge has no GitHub App"))
	}
	if err != nil {
		return a, err
	}
	return a, s.keys.openStrings(settingsScope, labelAppClientSecret, &a.ClientSecret, labelAppPrivateKey, &a.PrivateKey,
		labelAppWebhookSecret, &a.WebhookSecret)
}

// SaveGitHubApp implements Store.
func (s *PostgresStore) SaveGitHubApp(ctx context.Context, a GitHubApp) error {
	if err := s.keys.sealStrings(settingsScope, labelAppClientSecret, &a.ClientSecret, labelAppPrivateKey, &a.PrivateKey,
		labelAppWebhookSecret, &a.WebhookSecret); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO github_app (app_id, slug, name, html_url, owner, client_id, client_secret, private_key, webhook_secret, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT DO NOTHING`,
		a.AppID, a.Slug, a.Name, a.HTMLURL, a.Owner, a.ClientID, a.ClientSecret, a.PrivateKey, a.WebhookSecret, a.CreatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return kindError(ErrConflict, errors.New("DokForge already has a GitHub App; disconnect it first"))
	}
	return nil
}

// DeleteGitHubApp implements Store.
func (s *PostgresStore) DeleteGitHubApp(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM github_installations"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM github_app")
		return err
	})
}

// SaveInstallation implements Store. An account has one installation: a
// new one on the same account replaces the old.
func (s *PostgresStore) SaveInstallation(ctx context.Context, in Installation) error {
	if in.ID <= 0 || in.Account == "" {
		return kindError(ErrInvalid, fmt.Errorf("installation %d has no account", in.ID))
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM github_installations WHERE lower(account) = lower($1) AND id <> $2", in.Account, in.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO github_installations (id, account, account_type, repository_selection, suspended, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (id) DO UPDATE SET account = EXCLUDED.account, account_type = EXCLUDED.account_type,
			   repository_selection = EXCLUDED.repository_selection, suspended = EXCLUDED.suspended`,
			in.ID, in.Account, in.AccountType, in.RepositorySelection, in.Suspended, in.CreatedAt)
		return err
	})
}

// DeleteInstallation implements Store.
func (s *PostgresStore) DeleteInstallation(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM github_installations WHERE id = $1", id)
	return err
}

const installationCols = "id, account, account_type, repository_selection, suspended, created_at"

func scanInstallation(row pgx.Row) (Installation, error) {
	var in Installation
	err := row.Scan(&in.ID, &in.Account, &in.AccountType, &in.RepositorySelection, &in.Suspended, &in.CreatedAt)
	return in, err
}

// ListInstallations implements Store.
func (s *PostgresStore) ListInstallations(ctx context.Context) ([]Installation, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+installationCols+" FROM github_installations ORDER BY lower(account)")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Installation, error) { return scanInstallation(row) })
}

// InstallationFor implements Store.
func (s *PostgresStore) InstallationFor(ctx context.Context, account string) (Installation, error) {
	in, err := scanInstallation(s.pool.QueryRow(ctx,
		"SELECT "+installationCols+" FROM github_installations WHERE lower(account) = lower($1) AND NOT suspended", account))
	if errors.Is(err, pgx.ErrNoRows) {
		return in, kindError(ErrNotFound, fmt.Errorf("the GitHub App is not installed on %s", account))
	}
	return in, err
}
