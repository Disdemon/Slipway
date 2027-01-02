package state

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Roles, from most to least (ADR-031). There is one Owner.
const (
	// RoleOwner can do everything, and only the Owner can change an Admin.
	RoleOwner = "owner"
	// RoleAdmin runs the place: servers, members, settings, the audit log.
	RoleAdmin = "admin"
	// RoleDeveloper ships apps in the projects they can reach.
	RoleDeveloper = "developer"
	// RoleViewer can look but not change anything.
	RoleViewer = "viewer"
)

// RoleRank orders the roles: a role can do everything one of lower rank
// can. An unknown role is 0.
func RoleRank(role string) int {
	switch role {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleDeveloper:
		return 2
	case RoleViewer:
		return 1
	}
	return 0
}

// User is a person who signs in to the Control Center.
type User struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
	// PasswordHash is the argon2id hash, in PHC format.
	PasswordHash string `json:"-"`
	// TOTP reports two-factor sign-in on: TOTPSecret is set.
	TOTP       bool   `json:"totp"`
	TOTPSecret []byte `json:"-"`
	// MustChangePassword is set by a temporary password from an Admin:
	// until it is changed, the member can do nothing else.
	MustChangePassword bool `json:"must_change_password"`
	// AllProjects is false when a Developer or Viewer can reach only
	// Projects. Owners and Admins reach every project.
	AllProjects bool     `json:"all_projects"`
	Projects    []string `json:"projects"`
	// LastSeenAt is the member's last use of a session or token, filled in
	// only by ListUsers.
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	// HasPassword is false for a member who signs in only with single
	// sign-on or a passkey.
	HasPassword bool `json:"has_password"`
	// Passkeys counts the member's passkeys.
	Passkeys int `json:"passkeys"`
	// SSO lists the providers the member's accounts are linked at.
	SSO []string `json:"sso"`
	// SignInMethod and SignedInAt say how and when the session a request
	// used began: password, passkey or sso:<provider>. They are set only
	// for a session, and "token" for an API token.
	SignInMethod string     `json:"sign_in_method,omitempty"`
	SignedInAt   *time.Time `json:"signed_in_at,omitempty"`
}

// Sign-in methods a session records.
const (
	SignInPassword = "password"
	SignInPasskey  = "passkey"
	SignInToken    = "token"
	signInSSO      = "sso:"
)

// SignInSSO is the method of a session begun at a provider.
func SignInSSO(provider string) string { return signInSSO + provider }

// StrongSignIn reports whether the session signed in with a passkey or
// single sign-on, which meet a rule requiring two-factor sign-in.
func (u User) StrongSignIn() bool {
	return u.SignInMethod == SignInPasskey || strings.HasPrefix(u.SignInMethod, signInSSO)
}

// CanReach reports whether the user can see a project.
func (u User) CanReach(project string) bool {
	return u.AllProjects || RoleRank(u.Role) >= RoleRank(RoleAdmin) || slices.Contains(u.Projects, project)
}

// Limited reports whether the user reaches only some projects.
func (u User) Limited() bool {
	return !u.AllProjects && RoleRank(u.Role) < RoleRank(RoleAdmin)
}

// OnlyProjects are the projects of a user limited to some, or nil for one who
// reaches every project.
func (u User) OnlyProjects() []string {
	if !u.Limited() {
		return nil
	}
	return append([]string{}, u.Projects...)
}

// Session is a signed-in browser.
type Session struct {
	// ID is the SHA-256 of the cookie value.
	ID         []byte    `json:"-"`
	UserID     string    `json:"user_id"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	UserAgent  string    `json:"user_agent"`
	Address    string    `json:"address"`
	// Method is how the session signed in: password, passkey or
	// sso:<provider>.
	Method string `json:"method"`
}

// APIToken is a token for the CLI or automation.
type APIToken struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	// Prefix is the start of the token, to tell tokens apart.
	Prefix     string     `json:"prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	// ReadOnly limits the token to what a Viewer can do.
	ReadOnly bool `json:"read_only,omitempty"`
	// Projects, when set, limits the token to these projects, as a
	// Developer at most: org-wide Admin powers need an unlimited token.
	Projects []string `json:"projects,omitempty"`
	// ExpiresAt, when set, is when the token stops working.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// App: an AI tool that signed in with the member's account, not a token
	// they made. It works only for the MCP server, and ExpiresAt moves on
	// each time the tool renews it.
	App bool `json:"app,omitempty"`
	// RenewBy, for an app, is when it must sign in again unless it is used.
	RenewBy *time.Time `json:"renew_by,omitempty"`
	// Client is the app's OAuth client ID.
	Client string `json:"-"`
	// Hash is the SHA-256 of the token.
	Hash []byte `json:"-"`
	// RenewHash is the SHA-256 of the app's renewal key.
	RenewHash []byte `json:"-"`
	// FamilyHash is the SHA-256 of what all its renewal keys share.
	FamilyHash []byte `json:"-"`
}

// Scoped reports whether the token is narrower than its owner: read-only,
// limited to projects, or expiring.
func (t APIToken) Scoped() bool { return t.ReadOnly || len(t.Projects) > 0 || t.ExpiresAt != nil }

// Narrow returns u as a request with token t may act: at most a Viewer
// with a read-only token, and at most a Developer on the token's projects
// with a project-limited one.
func (t APIToken) Narrow(u User) User {
	// Owners and Admins reach every project by their role; keep that when
	// the role comes down.
	if RoleRank(u.Role) >= RoleRank(RoleAdmin) {
		u.AllProjects = true
	}
	if t.ReadOnly && RoleRank(u.Role) > RoleRank(RoleViewer) {
		u.Role = RoleViewer
	}
	if len(t.Projects) > 0 {
		var reach []string
		for _, p := range t.Projects {
			if u.CanReach(p) {
				reach = append(reach, p)
			}
		}
		if RoleRank(u.Role) > RoleRank(RoleDeveloper) {
			u.Role = RoleDeveloper
		}
		u.AllProjects, u.Projects = false, reach
	}
	return u
}

// touchEvery is how often a session's or token's last use is written.
const touchEvery = time.Minute

// NormalizeEmail trims an email address and checks it has the shape of one.
func NormalizeEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	at := strings.LastIndex(email, "@")
	if at < 1 || at == len(email)-1 || len(email) > 254 || strings.ContainsAny(email, " \t\r\n<>\"") {
		return "", fmt.Errorf("%w: %q is not an email address", ErrInvalid, email)
	}
	return email, nil
}

const userCols = "users.id, users.email, users.role, users.created_at, users.password_hash, users.totp_secret, " +
	"users.must_change_password, users.all_projects, " +
	"ARRAY(SELECT p.name FROM member_projects mp JOIN projects p ON p.id = mp.project_id WHERE mp.user_id = users.id ORDER BY p.name), " +
	"(SELECT count(*) FROM passkeys pk WHERE pk.user_id = users.id), " +
	"ARRAY(SELECT ui.provider FROM user_identities ui WHERE ui.user_id = users.id GROUP BY ui.provider ORDER BY ui.provider)"

// scanUser scans userCols, then any extra columns into extra.
func (s *PostgresStore) scanUser(row pgx.Row, extra ...any) (User, error) {
	var u User
	err := row.Scan(append([]any{&u.ID, &u.Email, &u.Role, &u.CreatedAt, &u.PasswordHash, &u.TOTPSecret,
		&u.MustChangePassword, &u.AllProjects, &u.Projects, &u.Passkeys, &u.SSO}, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u.TOTP = u.TOTPSecret != nil
	u.HasPassword = u.PasswordHash != ""
	u.TOTPSecret, err = s.keys.openBytes(settingsScope, labelTOTPSecret, u.TOTPSecret)
	return u, err
}

// CountUsers implements Store.
func (s *PostgresStore) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&n)
	return n, err
}

// CreateUser implements Store.
func (s *PostgresStore) CreateUser(ctx context.Context, u User, onlyFirst bool) (User, error) {
	email, err := NormalizeEmail(u.Email)
	if err != nil {
		return User{}, err
	}
	if u.Role == "" {
		u.Role = RoleOwner
	}
	if RoleRank(u.Role) == 0 {
		return User{}, fmt.Errorf("%w: %q is not a role; use admin, developer or viewer", ErrInvalid, u.Role)
	}
	if RoleRank(u.Role) >= RoleRank(RoleAdmin) {
		u.AllProjects = true
	}
	if u.ID == "" {
		u.ID = "usr_" + randomHex(8)
	}
	u.Email = email
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if onlyFirst {
			// Two setups at once must not both succeed.
			if _, err := tx.Exec(ctx, "LOCK TABLE users IN EXCLUSIVE MODE"); err != nil {
				return err
			}
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return fmt.Errorf("%w: the server already has an account", ErrConflict)
			}
		}
		_, err := tx.Exec(ctx, "INSERT INTO users (id, email, password_hash, role, created_at, must_change_password, all_projects) "+
			"VALUES ($1, $2, $3, $4, $5, $6, $7)",
			u.ID, u.Email, u.PasswordHash, u.Role, u.CreatedAt, u.MustChangePassword, u.AllProjects)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			if pgErr.ConstraintName == "users_one_owner" {
				return fmt.Errorf("%w: there is already an owner", ErrConflict)
			}
			return fmt.Errorf("%w: %s already has an account", ErrConflict, u.Email)
		}
		if err != nil {
			return err
		}
		u.Projects, err = setMemberProjects(ctx, tx, u.ID, u.AllProjects, u.Projects)
		return err
	})
	return u, err
}

// UserByEmail implements Store.
func (s *PostgresStore) UserByEmail(ctx context.Context, email string) (User, error) {
	return s.scanUser(s.pool.QueryRow(ctx, "SELECT "+userCols+" FROM users WHERE lower(email) = lower($1)", strings.TrimSpace(email)))
}

// SetPassword implements Store.
func (s *PostgresStore) SetPassword(ctx context.Context, email, hash string) (User, error) {
	var u User
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		u, err = s.scanUser(tx.QueryRow(ctx,
			"UPDATE users SET password_hash = $2, must_change_password = false WHERE lower(email) = lower($1) RETURNING "+userCols,
			strings.TrimSpace(email), hash))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM sessions WHERE user_id = $1", u.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM devices WHERE user_id = $1", u.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM api_tokens WHERE user_id = $1", u.ID)
		return err
	})
	return u, err
}

// CreateSession implements Store.
func (s *PostgresStore) CreateSession(ctx context.Context, sess Session) error {
	// Ended sessions are cleared out as new ones begin.
	if _, err := s.pool.Exec(ctx, "DELETE FROM sessions WHERE expires_at <= $1", sess.CreatedAt); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx,
		"INSERT INTO sessions (id, user_id, created_at, last_seen_at, expires_at, user_agent, address, method) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)",
		sess.ID, sess.UserID, sess.CreatedAt, sess.LastSeenAt, sess.ExpiresAt, sess.UserAgent, sess.Address, cmp.Or(sess.Method, SignInPassword))
	return err
}

// SessionUser implements Store.
func (s *PostgresStore) SessionUser(ctx context.Context, id []byte, now time.Time, idle time.Duration) (User, Session, error) {
	sess := Session{ID: id}
	u, err := s.scanUser(s.pool.QueryRow(ctx, "SELECT "+userCols+", "+
		"s.user_id, s.created_at, s.last_seen_at, s.expires_at, s.user_agent, s.address, s.method "+
		"FROM sessions s JOIN users ON users.id = s.user_id WHERE s.id = $1", id),
		&sess.UserID, &sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt, &sess.UserAgent, &sess.Address, &sess.Method)
	if err != nil {
		return User{}, Session{}, err
	}
	u.SignInMethod, u.SignedInAt = sess.Method, &sess.CreatedAt
	if !now.Before(sess.ExpiresAt) || !now.Before(sess.LastSeenAt.Add(idle)) {
		_, _ = s.pool.Exec(ctx, "DELETE FROM sessions WHERE id = $1", id)
		return User{}, Session{}, ErrNotFound
	}
	if now.Sub(sess.LastSeenAt) >= touchEvery {
		if _, err := s.pool.Exec(ctx, "UPDATE sessions SET last_seen_at = $2 WHERE id = $1", id, now); err != nil {
			return User{}, Session{}, err
		}
		sess.LastSeenAt = now
	}
	return u, sess, nil
}

// DeleteSession implements Store.
func (s *PostgresStore) DeleteSession(ctx context.Context, id []byte) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM sessions WHERE id = $1", id)
	return err
}

// SessionAddresses implements Store.
func (s *PostgresStore) SessionAddresses(ctx context.Context, email string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT s.address FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE lower(u.email) = lower($1) AND s.address <> ''`, strings.TrimSpace(email))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

const tokenCols = "id, user_id, name, prefix, created_at, last_used_at, read_only, coalesce(projects, '{}'), expires_at, hash, client, renew_by"

func scanToken(row pgx.Row) (APIToken, error) {
	var t APIToken
	err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &t.CreatedAt, &t.LastUsedAt, &t.ReadOnly, &t.Projects, &t.ExpiresAt, &t.Hash, &t.Client, &t.RenewBy)
	t.App = t.Client != ""
	if len(t.Projects) == 0 {
		t.Projects = nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return APIToken{}, ErrNotFound
	}
	return t, err
}

// maxTokensPerUser bounds how many API tokens one user can hold.
const maxTokensPerUser = 100

// CreateAPIToken implements Store.
func (s *PostgresStore) CreateAPIToken(ctx context.Context, t APIToken) (APIToken, error) {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" || len(t.Name) > 100 {
		return APIToken{}, fmt.Errorf("%w: a token needs a name of up to 100 characters", ErrInvalid)
	}
	if t.ID == "" {
		t.ID = "tok_" + randomHex(8)
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Apps nobody used for long do not count.
		if _, err := tx.Exec(ctx, "DELETE FROM api_tokens WHERE user_id = $1 AND renew_by < $2", t.UserID, t.CreatedAt); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM api_tokens WHERE user_id = $1", t.UserID).Scan(&n); err != nil {
			return err
		}
		if n >= maxTokensPerUser {
			return fmt.Errorf("%w: you have %d tokens; revoke some first", ErrConflict, n)
		}
		var projects []string
		if len(t.Projects) > 0 {
			slices.Sort(t.Projects)
			t.Projects = slices.Compact(t.Projects)
			var found []string
			rows, err := tx.Query(ctx, "SELECT name FROM projects WHERE name = ANY($1)", t.Projects)
			if err != nil {
				return err
			}
			if found, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return err
			}
			for _, p := range t.Projects {
				if !slices.Contains(found, p) {
					return fmt.Errorf("%w: project %s does not exist", ErrInvalid, p)
				}
			}
			projects = t.Projects
		}
		_, err := tx.Exec(ctx, `INSERT INTO api_tokens (id, user_id, name, hash, prefix, created_at, read_only, projects, expires_at, client, renew_hash, family_hash, renew_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
			t.ID, t.UserID, t.Name, t.Hash, t.Prefix, t.CreatedAt, t.ReadOnly, projects, t.ExpiresAt, t.Client, t.RenewHash, t.FamilyHash, t.RenewBy)
		return err
	})
	return t, err
}

// TokenUser implements Store.
func (s *PostgresStore) TokenUser(ctx context.Context, hash []byte, now time.Time) (User, APIToken, error) {
	t, err := scanToken(s.pool.QueryRow(ctx, "SELECT "+tokenCols+" FROM api_tokens WHERE hash = $1", hash))
	if err != nil {
		return User{}, APIToken{}, err
	}
	if t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
		return User{}, APIToken{}, ErrNotFound
	}
	u, err := s.scanUser(s.pool.QueryRow(ctx, "SELECT "+userCols+" FROM users WHERE id = $1", t.UserID))
	if err != nil {
		return User{}, APIToken{}, err
	}
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) >= touchEvery {
		if _, err := s.pool.Exec(ctx, "UPDATE api_tokens SET last_used_at = $2 WHERE id = $1", t.ID, now); err != nil {
			return User{}, APIToken{}, err
		}
		t.LastUsedAt = &now
	}
	return u, t, nil
}

// ListAPITokens implements Store.
func (s *PostgresStore) ListAPITokens(ctx context.Context, userID string) ([]APIToken, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+tokenCols+" FROM api_tokens WHERE user_id = $1 ORDER BY created_at DESC, id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIToken{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Renewal is the next token and renewal key of an app.
type Renewal struct {
	Hash, RenewHash    []byte
	Prefix             string
	ExpiresAt, RenewBy time.Time
}

// RenewAPIToken implements Store. A renewal key works once. One of the same
// family that is not the newest means that somebody holds a copy, so the app
// is signed out: ErrConflict.
func (s *PostgresStore) RenewAPIToken(ctx context.Context, key, family []byte, client string, next Renewal, now time.Time) (APIToken, error) {
	t, err := scanToken(s.pool.QueryRow(ctx, `UPDATE api_tokens
		SET hash = $3, prefix = $4, expires_at = $5, renew_hash = $6, renew_by = $7
		WHERE renew_hash = $1 AND client = $2 AND renew_by > $8 RETURNING `+tokenCols,
		key, client, next.Hash, next.Prefix, next.ExpiresAt, next.RenewHash, next.RenewBy, now))
	if !errors.Is(err, ErrNotFound) {
		return t, err
	}
	tag, err := s.pool.Exec(ctx, "DELETE FROM api_tokens WHERE family_hash = $1 AND renew_hash <> $2", family, key)
	if err != nil {
		return APIToken{}, err
	}
	if tag.RowsAffected() > 0 {
		return APIToken{}, fmt.Errorf("%w: this renewal key was used before", ErrConflict)
	}
	return APIToken{}, ErrNotFound
}

// DeleteAPIToken implements Store.
func (s *PostgresStore) DeleteAPIToken(ctx context.Context, userID, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM api_tokens WHERE user_id = $1 AND id = $2", userID, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// EnableTOTP implements Store.
func (s *PostgresStore) EnableTOTP(ctx context.Context, userID string, secret []byte, step int64, recovery [][]byte) error {
	sealed, err := s.keys.seal(settingsScope, labelTOTPSecret, secret)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE users SET totp_secret = $2, totp_last_step = $3 WHERE id = $1 AND totp_secret IS NULL",
			userID, []byte(sealed), step)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: two-factor sign-in is already on; turn it off first to set it up again", ErrConflict)
		}
		return setRecoveryCodes(ctx, tx, userID, recovery)
	})
}

// DisableTOTP implements Store.
func (s *PostgresStore) DisableTOTP(ctx context.Context, userID string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE users SET totp_secret = NULL, totp_last_step = 0 WHERE id = $1", userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM recovery_codes WHERE user_id = $1", userID)
		return err
	})
}

// UseTOTPStep implements Store.
func (s *PostgresStore) UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, "UPDATE users SET totp_last_step = $2 WHERE id = $1 AND totp_secret IS NOT NULL AND totp_last_step < $2",
		userID, step)
	return tag.RowsAffected() == 1, err
}

// UseRecoveryCode implements Store.
func (s *PostgresStore) UseRecoveryCode(ctx context.Context, userID string, hash []byte) (bool, error) {
	tag, err := s.pool.Exec(ctx, "DELETE FROM recovery_codes WHERE user_id = $1 AND hash = $2", userID, hash)
	return tag.RowsAffected() == 1, err
}

// SetRecoveryCodes implements Store.
func (s *PostgresStore) SetRecoveryCodes(ctx context.Context, userID string, hashes [][]byte) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return setRecoveryCodes(ctx, tx, userID, hashes) })
}

func setRecoveryCodes(ctx context.Context, tx pgx.Tx, userID string, hashes [][]byte) error {
	if _, err := tx.Exec(ctx, "DELETE FROM recovery_codes WHERE user_id = $1", userID); err != nil {
		return err
	}
	for _, h := range hashes {
		if _, err := tx.Exec(ctx, "INSERT INTO recovery_codes (user_id, hash) VALUES ($1, $2) ON CONFLICT DO NOTHING", userID, h); err != nil {
			return err
		}
	}
	return nil
}

// CountRecoveryCodes implements Store.
func (s *PostgresStore) CountRecoveryCodes(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT count(*) FROM recovery_codes WHERE user_id = $1", userID).Scan(&n)
	return n, err
}
