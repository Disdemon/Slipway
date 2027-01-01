package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Disdemon/Slipway/internal/seal"
)

// Secrets at rest: see docs/adr/0027-secrets-at-rest.md. Every secret the
// store keeps is sealed with a data key: the project's, for what belongs to
// a project, or the settings key for the rest. The data keys are wrapped by
// the master key, which the store is given and never writes.

// What each sealed column holds; a value opens only as what it was sealed
// as.
const (
	labelSecrets       = "services.secrets"
	labelResolved      = "services.resolved_env"
	labelGitToken      = "services.git_token"
	labelWebhookSecret = "services.webhook_secret"
	labelDeployLink    = "services.deploy_link_secret"
	labelPublicKey     = "services.public_key"

	labelPendingPasswords = "services.pending_passwords"

	labelAppClientSecret  = "github_app.client_secret"
	labelAppPrivateKey    = "github_app.private_key"
	labelAppWebhookSecret = "github_app.webhook_secret"
	labelS3SecretKey      = "backup_storage.secret_key"
	labelAIKey            = "ai_settings.api_key"
	labelSMTPPassword     = "smtp_settings.password"
	labelChannelURL       = "alert_channels.url"
	labelChannelSecret    = "alert_channels.secret"
	labelTOTPSecret       = "users.totp_secret"
	labelConnectionToken  = "git_connections.token"
	labelConnectionSecret = "git_connections.webhook_secret"
	labelRegistryPassword = "registry_logins.password"
	labelCatalogueToken   = "template_catalogues.token"
	labelCloudToken       = "cloud_tokens.token"
	labelDNSToken         = "dns_settings.token"
	labelTunnelToken      = "tunnels.token"
	labelCertKey          = "wildcard_certs.key_pem"
	labelACMEKey          = "acme_account.key_pem"
	labelSSOSecret        = "sso_providers.client_secret"
	labelDrainURL         = "log_drains.url"
	labelDrainHeaders     = "log_drains.headers"

	labelRepositoryPassword = "backup_repositories.password"

	labelDeviceEndpoint = "devices.endpoint"
	labelDeviceKeys     = "devices.keys"
	labelPushKey        = "push_key.private_key"
)

// settingsScope is the data key of what belongs to no project.
const settingsScope = "settings"

// auditScope is the data key whose MAC chains the audit log.
const auditScope = "audit"

func projectScope(projectID string) string { return "project:" + projectID }

// ErrNoMasterKey is returned for a secret when the store was not given the
// master key.
var ErrNoMasterKey = errors.New("the store has no master key to seal secrets with")

// keyring holds the master key and the data keys it has opened.
type keyring struct {
	master seal.Key
	pool   *pgxpool.Pool
	mu     sync.Mutex
	boxes  map[string]*seal.Box
}

// box returns the data key of a scope, opening it the first time.
func (k *keyring) box(scope string) (*seal.Box, error) {
	if k == nil {
		return nil, ErrNoMasterKey
	}
	k.mu.Lock()
	b := k.boxes[scope]
	k.mu.Unlock()
	if b != nil {
		return b, nil
	}
	// Made by another slipd process since this one started.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wrapped []byte
	var masterID string
	err := k.pool.QueryRow(ctx, "SELECT wrapped, master_id FROM data_keys WHERE scope = $1", scope).Scan(&wrapped, &masterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("no data key for %s", scope)
	}
	if err != nil {
		return nil, err
	}
	return k.add(scope, wrapped, masterID)
}

// add opens a wrapped data key and keeps it.
func (k *keyring) add(scope string, wrapped []byte, masterID string) (*seal.Box, error) {
	if masterID != k.master.ID() {
		return nil, errWrongMaster
	}
	data, err := seal.Unwrap(k.master, wrapped, scope)
	if err != nil {
		return nil, err
	}
	b := seal.NewBox(data)
	k.mu.Lock()
	k.boxes[scope] = b
	k.mu.Unlock()
	return b, nil
}

var errWrongMaster = errors.New("the master key file is not the one the database's data keys were made with; restore the key file from your backup")

// newKey makes the data key of a scope in tx, and keeps it.
func (k *keyring) newKey(ctx context.Context, tx pgx.Tx, scope, projectID string, now time.Time) error {
	if k == nil {
		return ErrNoMasterKey
	}
	data, err := seal.NewKey()
	if err != nil {
		return err
	}
	wrapped := seal.Wrap(k.master, data, scope)
	if _, err := tx.Exec(ctx, "INSERT INTO data_keys (scope, project_id, wrapped, master_id, created_at) VALUES ($1, nullif($2, ''), $3, $4, $5)",
		scope, projectID, wrapped, k.master.ID(), now); err != nil {
		return err
	}
	// A key wrapped by a master key that was rotated away could not be read
	// after the next start. A rotation waits for this transaction, or this one
	// waited for it and sees what it did.
	var rotated bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM data_keys WHERE master_id <> $1)", k.master.ID()).Scan(&rotated); err != nil {
		return err
	}
	if rotated {
		return fmt.Errorf("%w; restart slipd", ErrMasterKeyChanged)
	}
	k.mu.Lock()
	k.boxes[scope] = seal.NewBox(data)
	k.mu.Unlock()
	return nil
}

// seal seals a value of a scope; label names the column it goes in.
func (k *keyring) seal(scope, label string, plain []byte) (string, error) {
	b, err := k.box(scope)
	if err != nil {
		return "", err
	}
	return b.Seal(label, plain), nil
}

// open opens a sealed value. A value not sealed is returned as it is: it
// was stored before secrets were sealed, and UnlockSecrets seals it.
func (k *keyring) open(scope, label, v string) ([]byte, error) {
	if !seal.IsSealed(v) {
		return []byte(v), nil
	}
	b, err := k.box(scope)
	if err != nil {
		return nil, err
	}
	return b.Open(label, v)
}

// sealString and openString are seal and open for text columns; the empty
// string stays empty.
func (k *keyring) sealString(scope, label, v string) (string, error) {
	if v == "" {
		return "", nil
	}
	return k.seal(scope, label, []byte(v))
}

func (k *keyring) openString(scope, label, v string) (string, error) {
	if v == "" {
		return "", nil
	}
	b, err := k.open(scope, label, v)
	return string(b), err
}

// sealStrings seals several text values of one scope, each with its
// label, in place: sealStrings(scope, label1, &v1, label2, &v2...).
func (k *keyring) sealStrings(scope string, pairs ...any) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		p := pairs[i+1].(*string)
		v, err := k.sealString(scope, pairs[i].(string), *p)
		if err != nil {
			return err
		}
		*p = v
	}
	return nil
}

// openStrings opens several text values of one scope in place, as
// sealStrings sealed them.
func (k *keyring) openStrings(scope string, pairs ...any) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		p := pairs[i+1].(*string)
		v, err := k.openString(scope, pairs[i].(string), *p)
		if err != nil {
			return err
		}
		*p = v
	}
	return nil
}

// openBytes opens a bytea column sealed as text; nil stays nil.
func (k *keyring) openBytes(scope, label string, raw []byte) ([]byte, error) {
	if raw == nil {
		return nil, nil
	}
	return k.open(scope, label, string(raw))
}

// sealJSON seals a value as a JSON string, for jsonb columns.
func (k *keyring) sealJSON(scope, label string, v any) ([]byte, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	sealed, err := k.seal(scope, label, plain)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sealed)
}

// openJSON opens a jsonb column sealJSON wrote, or one stored as plain
// JSON before secrets were sealed, into v.
func (k *keyring) openJSON(scope, label string, raw []byte, v any) error {
	var sealed string
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &sealed); err != nil {
			return err
		}
		plain, err := k.open(scope, label, sealed)
		if err != nil {
			return err
		}
		raw = plain
	}
	return json.Unmarshal(raw, v)
}

// A text column whose values are sealed with the settings key.
type settingsColumn struct{ table, key, column, label string }

var settingsColumns = []settingsColumn{
	{"github_app", "singleton", "client_secret", labelAppClientSecret},
	{"github_app", "singleton", "private_key", labelAppPrivateKey},
	{"github_app", "singleton", "webhook_secret", labelAppWebhookSecret},
	{"backup_storage", "singleton", "secret_key", labelS3SecretKey},
	{"ai_settings", "singleton", "api_key", labelAIKey},
	{"smtp_settings", "singleton", "password", labelSMTPPassword},
	{"alert_channels", "id", "url", labelChannelURL},
	{"alert_channels", "id", "secret", labelChannelSecret},
	{"git_connections", "id", "token", labelConnectionToken},
	{"git_connections", "id", "webhook_secret", labelConnectionSecret},
	{"registry_logins", "id", "password", labelRegistryPassword},
	{"template_catalogues", "id", "token", labelCatalogueToken},
	{"cloud_tokens", "provider", "token", labelCloudToken},
	{"dns_settings", "singleton", "token", labelDNSToken},
	{"tunnels", "node_id", "token", labelTunnelToken},
	{"wildcard_certs", "name", "key_pem", labelCertKey},
	{"acme_account", "singleton", "key_pem", labelACMEKey},
	{"sso_providers", "id", "client_secret", labelSSOSecret},
	{"log_drains", "id", "url", labelDrainURL},
	{"log_drains", "id", "headers", labelDrainHeaders},
	{"backup_repositories", "service_id", "password", labelRepositoryPassword},
	{"devices", "id", "endpoint", labelDeviceEndpoint},
	{"devices", "id", "keys", labelDeviceKeys},
	{"push_key", "singleton", "private_key", labelPushKey},
}

// MasterKeyID returns the ID of the master key the database's data keys
// are wrapped with, or "" if there are none yet.
func (s *PostgresStore) MasterKeyID(ctx context.Context) (string, error) {
	var ids []string
	rows, err := s.pool.Query(ctx, "SELECT DISTINCT master_id FROM data_keys")
	if err != nil {
		return "", err
	}
	if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return "", err
	}
	switch len(ids) {
	case 0:
		return "", nil
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("the data keys are wrapped by %d different master keys", len(ids))
}

// UnlockSecrets gives the store the master key, which it needs to read or
// write any secret. It makes the data keys that are missing: the settings
// key, and a key for each project made before secrets were sealed. Then it
// seals every secret still stored as plain text, and returns how many.
func (s *PostgresStore) UnlockSecrets(ctx context.Context, master seal.Key, now time.Time) (int, error) {
	k := &keyring{master: master, pool: s.pool, boxes: map[string]*seal.Box{}}
	rows, err := s.pool.Query(ctx, "SELECT scope, wrapped, master_id FROM data_keys")
	if err != nil {
		return 0, err
	}
	type dataKey struct {
		Scope    string
		Wrapped  []byte
		MasterID string
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[dataKey])
	if err != nil {
		return 0, err
	}
	for _, dk := range keys {
		if _, err := k.add(dk.Scope, dk.Wrapped, dk.MasterID); err != nil {
			return 0, err
		}
	}
	n := 0
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Another slipd process starting at once waits here.
		if _, err := tx.Exec(ctx, "LOCK TABLE data_keys IN EXCLUSIVE MODE"); err != nil {
			return err
		}
		var missing []string
		rows, err := tx.Query(ctx, `SELECT s FROM unnest(ARRAY['settings', 'audit']) s WHERE NOT EXISTS (SELECT 1 FROM data_keys WHERE scope = s)
			UNION ALL SELECT id FROM projects p WHERE NOT EXISTS (SELECT 1 FROM data_keys d WHERE d.project_id = p.id)`)
		if err != nil {
			return err
		}
		if missing, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		for _, id := range missing {
			scope, projectID := projectScope(id), id
			if id == settingsScope || id == auditScope {
				scope, projectID = id, ""
			}
			if err := k.newKey(ctx, tx, scope, projectID, now); err != nil {
				return err
			}
		}
		n, err = sealPlainSecrets(ctx, tx, k)
		return err
	})
	if err != nil {
		return 0, err
	}
	s.keys = k
	return n, nil
}

// sealPlainSecrets seals the secrets stored before they were sealed.
func sealPlainSecrets(ctx context.Context, tx pgx.Tx, k *keyring) (int, error) {
	n := 0
	for _, c := range settingsColumns {
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT %[2]s::text, %[3]s FROM %[1]s WHERE %[3]s <> '' AND %[3]s NOT LIKE 'sw1.%%'`,
			c.table, c.key, c.column))
		if err != nil {
			return n, err
		}
		type row struct{ Key, Value string }
		plain, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
		if err != nil {
			return n, err
		}
		for _, r := range plain {
			sealed, err := k.sealString(settingsScope, c.label, r.Value)
			if err != nil {
				return n, err
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("UPDATE %[1]s SET %[3]s = $1 WHERE %[2]s::text = $2", c.table, c.key, c.column), sealed, r.Key); err != nil {
				return n, err
			}
			n++
		}
	}

	rows, err := tx.Query(ctx, `SELECT id, totp_secret FROM users WHERE substring(totp_secret from 1 for 4) <> 'sw1.'::bytea`)
	if err != nil {
		return n, err
	}
	type user struct {
		ID     string
		Secret []byte
	}
	users, err := pgx.CollectRows(rows, pgx.RowToStructByPos[user])
	if err != nil {
		return n, err
	}
	for _, u := range users {
		sealed, err := k.seal(settingsScope, labelTOTPSecret, u.Secret)
		if err != nil {
			return n, err
		}
		if _, err := tx.Exec(ctx, "UPDATE users SET totp_secret = $2 WHERE id = $1", u.ID, []byte(sealed)); err != nil {
			return n, err
		}
		n++
	}

	rows, err = tx.Query(ctx, `SELECT id, project_id, secrets, resolved_env, coalesce(git_token, ''), coalesce(webhook_secret, '') FROM services
		WHERE jsonb_typeof(secrets) = 'object' OR jsonb_typeof(resolved_env) = 'object'
		   OR git_token NOT LIKE 'sw1.%' OR webhook_secret NOT LIKE 'sw1.%'`)
	if err != nil {
		return n, err
	}
	type service struct {
		ID, ProjectID     string
		Secrets, Resolved []byte
		Token, Webhook    string
	}
	services, err := pgx.CollectRows(rows, pgx.RowToStructByPos[service])
	if err != nil {
		return n, err
	}
	for _, svc := range services {
		scope := projectScope(svc.ProjectID)
		var secrets, resolved map[string]string
		if err := k.openJSON(scope, labelSecrets, svc.Secrets, &secrets); err != nil {
			return n, err
		}
		sealedSecrets, err := k.sealJSON(scope, labelSecrets, nonNil(secrets))
		if err != nil {
			return n, err
		}
		var sealedResolved []byte
		if svc.Resolved != nil {
			if err := k.openJSON(scope, labelResolved, svc.Resolved, &resolved); err != nil {
				return n, err
			}
			if sealedResolved, err = k.sealJSON(scope, labelResolved, resolved); err != nil {
				return n, err
			}
		}
		for _, p := range []struct {
			label string
			v     *string
		}{{labelGitToken, &svc.Token}, {labelWebhookSecret, &svc.Webhook}} {
			plain, err := k.openString(scope, p.label, *p.v)
			if err != nil {
				return n, err
			}
			if *p.v, err = k.sealString(scope, p.label, plain); err != nil {
				return n, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE services SET secrets = $2, resolved_env = $3, git_token = nullif($4, ''), webhook_secret = nullif($5, '')
			WHERE id = $1`, svc.ID, sealedSecrets, sealedResolved, svc.Token, svc.Webhook); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// RotateMasterKey wraps every data key with next instead of current, in
// one transaction; the secrets they seal are not touched. slipd must not be
// running: it keeps current to wrap the keys of new projects.
func (s *PostgresStore) RotateMasterKey(ctx context.Context, current, next seal.Key) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE data_keys IN EXCLUSIVE MODE"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT scope, wrapped, master_id FROM data_keys")
		if err != nil {
			return err
		}
		type dataKey struct {
			Scope    string
			Wrapped  []byte
			MasterID string
		}
		keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[dataKey])
		if err != nil {
			return err
		}
		for _, dk := range keys {
			if dk.MasterID != current.ID() {
				return errWrongMaster
			}
			data, err := seal.Unwrap(current, dk.Wrapped, dk.Scope)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE data_keys SET wrapped = $2, master_id = $3 WHERE scope = $1",
				dk.Scope, seal.Wrap(next, data, dk.Scope), next.ID()); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// servingLock is the advisory lock a serving slipd holds.
const servingLock = 0x736c6970 // "slip"

// ServingLock is the lock a serving slipd holds for as long as it runs, so
// that slipd keys rotate can tell it is running.
type ServingLock struct {
	store *PostgresStore
	// conn holds the lock; nil while it is lost.
	conn *pgxpool.Conn
}

// HoldServingLock takes the lock. It reports false if another process holds
// it.
func (s *PostgresStore) HoldServingLock(ctx context.Context) (*ServingLock, bool, error) {
	l := &ServingLock{store: s}
	ok, err := l.take(ctx)
	if err != nil || !ok {
		return nil, false, err
	}
	return l, true, nil
}

func (l *ServingLock) take(ctx context.Context) (bool, error) {
	conn, err := l.store.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	var ok bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", servingLock).Scan(&ok); err != nil || !ok {
		conn.Release()
		return false, err
	}
	l.conn = conn
	return true, nil
}

// Release gives the lock back. Nothing may Watch it any more.
func (l *ServingLock) Release() {
	if l.conn == nil {
		return
	}
	_, _ = l.conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", servingLock)
	l.conn.Release()
	l.conn = nil
}

// ErrMasterKeyChanged is returned when the master key was rotated under a
// running slipd, which has to start again to read the new one.
var ErrMasterKeyChanged = errors.New("the master key was changed while slipd was running")

// Watch looks after the lock until ctx ends: Postgres forgets it when it
// restarts, and then it is taken again. It returns ErrMasterKeyChanged if the
// key was rotated in between.
func (l *ServingLock) Watch(ctx context.Context, every time.Duration, log *slog.Logger) error {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		if err := l.check(ctx, log); err != nil {
			return err
		}
	}
}

func (l *ServingLock) check(parent context.Context, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if l.conn != nil {
		if _, err := l.conn.Exec(ctx, "SELECT 1"); err == nil || parent.Err() != nil {
			return nil
		}
		// The pool throws a closed connection away.
		_ = l.conn.Conn().Close(ctx)
		l.conn.Release()
		l.conn = nil
		log.Warn("lost the connection that holds slipd's lock on the database; taking it again")
	}
	ok, err := l.take(ctx)
	switch {
	case err != nil:
		return nil // the database is away: the next look tries again
	case !ok:
		log.Warn("another process holds slipd's lock on the database: slipd keys rotate, or a second slipd, which must not run")
	}
	id, err := l.store.MasterKeyID(ctx)
	if err == nil && id != "" && l.store.keys != nil && id != l.store.keys.master.ID() {
		return ErrMasterKeyChanged
	}
	return nil
}
