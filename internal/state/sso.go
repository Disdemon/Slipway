package state

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Single sign-on providers.
const (
	SSOGoogle = "google"
	SSOGitHub = "github"
	SSOOIDC   = "oidc"
)

// SSOProvider is an identity provider members sign in with (ADR-045).
type SSOProvider struct {
	// ID is google, github or oidc.
	ID string `json:"id"`
	// Name is shown on the sign-in button; for google and github it is
	// the provider's own name.
	Name     string `json:"name"`
	ClientID string `json:"client_id"`
	// ClientSecret is sealed with the settings key and never sent back.
	ClientSecret string `json:"-"`
	// Issuer is an OpenID Connect provider's URL.
	Issuer string `json:"issuer,omitempty"`
	// TrustEmail counts an OpenID Connect provider's emails as verified
	// when it sends no email_verified claim, for providers such as Entra ID
	// that check addresses themselves.
	TrustEmail bool `json:"trust_email,omitempty"`
	// JoinDomains and JoinOrgs (GitHub only) let people who are not members
	// join at their first sign-in, as JoinRole, reaching JoinProjects, or
	// every project when it is empty.
	JoinDomains  []string  `json:"join_domains"`
	JoinOrgs     []string  `json:"join_orgs"`
	JoinRole     string    `json:"join_role"`
	JoinProjects []string  `json:"join_projects"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Identity is an account at a provider linked to a member.
type Identity struct {
	Provider   string    `json:"provider"`
	Subject    string    `json:"-"`
	UserID     string    `json:"-"`
	Email      string    `json:"email"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

// Passkey is a WebAuthn credential that signs a member in.
type Passkey struct {
	// ID is the credential ID; Key is it in URL-safe base64.
	ID     []byte `json:"-"`
	Key    string `json:"id"`
	UserID string `json:"-"`
	Name   string `json:"name"`
	// Credential is the WebAuthn library's JSON for the credential.
	Credential []byte     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// PasskeyKey is a credential ID as Passkey.Key spells it.
func PasskeyKey(id []byte) string { return base64.RawURLEncoding.EncodeToString(id) }

const ssoCols = "id, name, client_id, client_secret, issuer, trust_email, join_domains, join_orgs, join_role, join_projects, updated_at"

func (s *PostgresStore) scanSSOProvider(row pgx.Row) (SSOProvider, error) {
	var p SSOProvider
	err := row.Scan(&p.ID, &p.Name, &p.ClientID, &p.ClientSecret, &p.Issuer, &p.TrustEmail, &p.JoinDomains, &p.JoinOrgs,
		&p.JoinRole, &p.JoinProjects, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SSOProvider{}, ErrNotFound
	}
	if err != nil {
		return SSOProvider{}, err
	}
	p.ClientSecret, err = s.keys.openString(settingsScope, labelSSOSecret, p.ClientSecret)
	return p, err
}

// SSOProviders implements Store: google, then github, then oidc.
func (s *PostgresStore) SSOProviders(ctx context.Context) ([]SSOProvider, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+ssoCols+" FROM sso_providers ORDER BY array_position(ARRAY['google', 'github', 'oidc'], id)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SSOProvider{}
	for rows.Next() {
		p, err := s.scanSSOProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SSOProvider implements Store.
func (s *PostgresStore) SSOProvider(ctx context.Context, id string) (SSOProvider, error) {
	return s.scanSSOProvider(s.pool.QueryRow(ctx, "SELECT "+ssoCols+" FROM sso_providers WHERE id = $1", id))
}

// SaveSSOProvider implements Store. An empty ClientSecret keeps the one
// saved. A new OpenID Connect issuer unlinks the accounts at the old one,
// whose subjects mean nothing to the new.
func (s *PostgresStore) SaveSSOProvider(ctx context.Context, p SSOProvider) error {
	if p.JoinDomains == nil {
		p.JoinDomains = []string{}
	}
	if p.JoinOrgs == nil {
		p.JoinOrgs = []string{}
	}
	if p.JoinProjects == nil {
		p.JoinProjects = []string{}
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var oldSecret, oldIssuer string
		err := tx.QueryRow(ctx, "SELECT client_secret, issuer FROM sso_providers WHERE id = $1 FOR UPDATE", p.ID).Scan(&oldSecret, &oldIssuer)
		exists := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		secret := oldSecret
		if p.ClientSecret != "" {
			if secret, err = s.keys.sealString(settingsScope, labelSSOSecret, p.ClientSecret); err != nil {
				return err
			}
		} else if !exists {
			return fmt.Errorf("%w: give the client secret", ErrInvalid)
		} else if oldIssuer != p.Issuer && !sameHost(oldIssuer, p.Issuer) {
			return fmt.Errorf("%w: give the client secret again: the one saved is for the old issuer", ErrInvalid)
		}
		if exists && oldIssuer != p.Issuer {
			if _, err := tx.Exec(ctx, "DELETE FROM user_identities WHERE provider = $1", p.ID); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO sso_providers (`+ssoCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, client_id = EXCLUDED.client_id, client_secret = EXCLUDED.client_secret,
			issuer = EXCLUDED.issuer, trust_email = EXCLUDED.trust_email, join_domains = EXCLUDED.join_domains,
			join_orgs = EXCLUDED.join_orgs, join_role = EXCLUDED.join_role, join_projects = EXCLUDED.join_projects,
			updated_at = EXCLUDED.updated_at`,
			p.ID, p.Name, p.ClientID, secret, p.Issuer, p.TrustEmail, p.JoinDomains, p.JoinOrgs, p.JoinRole, p.JoinProjects, p.UpdatedAt)
		return err
	})
}

// DeleteSSOProvider implements Store; the accounts linked there go too.
func (s *PostgresStore) DeleteSSOProvider(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM sso_providers WHERE id = $1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// UserByIdentity implements Store, and records the sign-in.
func (s *PostgresStore) UserByIdentity(ctx context.Context, provider, subject, email string, now time.Time) (User, error) {
	var userID string
	err := s.pool.QueryRow(ctx, "UPDATE user_identities SET last_used_at = $3, email = $4 WHERE provider = $1 AND subject = $2 RETURNING user_id",
		provider, subject, now, email).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	return s.UserByID(ctx, userID)
}

// LinkIdentity implements Store.
func (s *PostgresStore) LinkIdentity(ctx context.Context, id Identity) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO user_identities (provider, subject, user_id, email, created_at, last_used_at)
		VALUES ($1, $2, $3, $4, $5, $5)`, id.Provider, id.Subject, id.UserID, id.Email, id.CreatedAt)
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: that account is linked to another member", ErrConflict)
	}
	return err
}

// ListIdentities implements Store.
func (s *PostgresStore) ListIdentities(ctx context.Context, userID string) ([]Identity, error) {
	rows, err := s.pool.Query(ctx, `SELECT provider, subject, user_id, email, created_at, last_used_at FROM user_identities
		WHERE user_id = $1 ORDER BY provider, created_at`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Identity, error) {
		var i Identity
		err := row.Scan(&i.Provider, &i.Subject, &i.UserID, &i.Email, &i.CreatedAt, &i.LastUsedAt)
		return i, err
	})
}

// UnlinkIdentities implements Store: the member's accounts at a provider.
func (s *PostgresStore) UnlinkIdentities(ctx context.Context, userID, provider string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM user_identities WHERE user_id = $1 AND provider = $2", userID, provider)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

const passkeyCols = "id, user_id, name, credential, created_at, last_used_at"

func scanPasskey(row pgx.Row) (Passkey, error) {
	var p Passkey
	err := row.Scan(&p.ID, &p.UserID, &p.Name, &p.Credential, &p.CreatedAt, &p.LastUsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Passkey{}, ErrNotFound
	}
	p.Key = PasskeyKey(p.ID)
	return p, err
}

// AddPasskey implements Store.
func (s *PostgresStore) AddPasskey(ctx context.Context, p Passkey) (Passkey, error) {
	_, err := s.pool.Exec(ctx, "INSERT INTO passkeys ("+passkeyCols+") VALUES ($1, $2, $3, $4, $5, NULL)",
		p.ID, p.UserID, p.Name, p.Credential, p.CreatedAt)
	if isUniqueViolation(err) {
		return Passkey{}, fmt.Errorf("%w: that passkey is added already", ErrConflict)
	}
	p.Key = PasskeyKey(p.ID)
	return p, err
}

// ListPasskeys implements Store, oldest first.
func (s *PostgresStore) ListPasskeys(ctx context.Context, userID string) ([]Passkey, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+passkeyCols+" FROM passkeys WHERE user_id = $1 ORDER BY created_at, id", userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Passkey, error) { return scanPasskey(row) })
}

// Passkey implements Store.
func (s *PostgresStore) Passkey(ctx context.Context, id []byte) (Passkey, error) {
	return scanPasskey(s.pool.QueryRow(ctx, "SELECT "+passkeyCols+" FROM passkeys WHERE id = $1", id))
}

// UsePasskey implements Store: it saves the credential's new signature
// count and flags after a sign-in.
func (s *PostgresStore) UsePasskey(ctx context.Context, id, credential []byte, now time.Time) error {
	_, err := s.pool.Exec(ctx, "UPDATE passkeys SET credential = $2, last_used_at = $3 WHERE id = $1", id, credential, now)
	return err
}

// DeletePasskey implements Store.
func (s *PostgresStore) DeletePasskey(ctx context.Context, userID string, id []byte) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM passkeys WHERE user_id = $1 AND id = $2", userID, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// DeletePasskeys implements Store: every passkey of a member.
func (s *PostgresStore) DeletePasskeys(ctx context.Context, userID string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM passkeys WHERE user_id = $1", userID)
	return err
}
