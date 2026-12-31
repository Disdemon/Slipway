package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TeamSettings are the rules for every member (ADR-031).
type TeamSettings struct {
	// RequireTOTP makes members without two-factor sign-in set it up before
	// they can do anything else.
	RequireTOTP bool `json:"require_totp"`
	// RequireSSO makes every member but the owner sign in with single
	// sign-on or a passkey: their passwords stop working.
	RequireSSO bool       `json:"require_sso"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}

// MemberUpdate is a change to a member's role and project limits.
type MemberUpdate struct {
	Role        string
	AllProjects bool
	// Projects are project names, used when AllProjects is false.
	Projects []string
}

// setMemberProjects replaces a member's project limits and returns the
// project names, sorted. Unknown names are an error.
func setMemberProjects(ctx context.Context, tx pgx.Tx, userID string, all bool, names []string) ([]string, error) {
	if _, err := tx.Exec(ctx, "DELETE FROM member_projects WHERE user_id = $1", userID); err != nil {
		return nil, err
	}
	if all {
		return []string{}, nil
	}
	want := []string{}
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(want, n) {
			want = append(want, n)
		}
	}
	if len(want) == 0 {
		return nil, fmt.Errorf("%w: choose at least one project, or give access to all of them", ErrInvalid)
	}
	tag, err := tx.Exec(ctx, "INSERT INTO member_projects (user_id, project_id) SELECT $1, id FROM projects WHERE name = ANY($2)",
		userID, want)
	if err != nil {
		return nil, err
	}
	if int(tag.RowsAffected()) != len(want) {
		var found []string
		if err := tx.QueryRow(ctx, "SELECT coalesce(array_agg(name), '{}') FROM projects WHERE name = ANY($1)", want).Scan(&found); err != nil {
			return nil, err
		}
		for _, n := range want {
			if !slices.Contains(found, n) {
				return nil, fmt.Errorf("%w: there is no project %q", ErrInvalid, n)
			}
		}
	}
	slices.Sort(want)
	return want, nil
}

// UserByID implements Store.
func (s *PostgresStore) UserByID(ctx context.Context, id string) (User, error) {
	return s.scanUser(s.pool.QueryRow(ctx, "SELECT "+userCols+" FROM users WHERE id = $1", id))
}

// ListUsers implements Store: every member, the owner first, then by email.
func (s *PostgresStore) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+userCols+", "+
		"greatest((SELECT max(last_seen_at) FROM sessions WHERE user_id = users.id), "+
		"(SELECT max(last_used_at) FROM api_tokens WHERE user_id = users.id)) "+
		"FROM users ORDER BY users.role = 'owner' DESC, lower(users.email)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var seen *time.Time
		u, err := s.scanUser(rows, &seen)
		if err != nil {
			return nil, err
		}
		u.LastSeenAt = seen
		u.TOTPSecret = nil
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateMember implements Store. The owner's role cannot change, and no one
// becomes the owner this way.
func (s *PostgresStore) UpdateMember(ctx context.Context, id string, m MemberUpdate) (User, error) {
	switch RoleRank(m.Role) {
	case 0:
		return User{}, fmt.Errorf("%w: %q is not a role; use admin, developer or viewer", ErrInvalid, m.Role)
	case RoleRank(RoleOwner):
		return User{}, fmt.Errorf("%w: there is one owner, and it cannot be handed over here", ErrInvalid)
	case RoleRank(RoleAdmin):
		m.AllProjects = true
	}
	var u User
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var role string
		err := tx.QueryRow(ctx, "SELECT role FROM users WHERE id = $1 FOR UPDATE", id).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if role == RoleOwner {
			return fmt.Errorf("%w: the owner's role cannot be changed", ErrInvalid)
		}
		if _, err := tx.Exec(ctx, "UPDATE users SET role = $2, all_projects = $3 WHERE id = $1", id, m.Role, m.AllProjects); err != nil {
			return err
		}
		if _, err := setMemberProjects(ctx, tx, id, m.AllProjects, m.Projects); err != nil {
			return err
		}
		u, err = s.scanUser(tx.QueryRow(ctx, "SELECT "+userCols+" FROM users WHERE id = $1", id))
		return err
	})
	return u, err
}

// SetMemberPassword implements Store: it gives a member a new password,
// ends their sessions except keepSession, if set, and revokes their tokens.
func (s *PostgresStore) SetMemberPassword(ctx context.Context, id, hash string, mustChange bool, keepSession []byte) (User, error) {
	var u User
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		u, err = s.scanUser(tx.QueryRow(ctx,
			"UPDATE users SET password_hash = $2, must_change_password = $3 WHERE id = $1 RETURNING "+userCols, id, hash, mustChange))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM sessions WHERE user_id = $1 AND id IS DISTINCT FROM $2", id, keepSession); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM devices WHERE user_id = $1", id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM api_tokens WHERE user_id = $1", id)
		return err
	})
	return u, err
}

// DeleteUser implements Store. The owner cannot be removed.
func (s *PostgresStore) DeleteUser(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var role string
		err := tx.QueryRow(ctx, "SELECT role FROM users WHERE id = $1 FOR UPDATE", id).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if role == RoleOwner {
			return fmt.Errorf("%w: the owner cannot be removed", ErrInvalid)
		}
		_, err = tx.Exec(ctx, "DELETE FROM users WHERE id = $1", id)
		return err
	})
}

// TeamSettings implements Store. With none saved, every rule is off.
func (s *PostgresStore) TeamSettings(ctx context.Context) (TeamSettings, error) {
	var t TeamSettings
	var at time.Time
	err := s.pool.QueryRow(ctx, "SELECT require_totp, require_sso, updated_at FROM team_settings").Scan(&t.RequireTOTP, &t.RequireSSO, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return TeamSettings{}, nil
	}
	if err != nil {
		return TeamSettings{}, err
	}
	t.UpdatedAt = &at
	return t, nil
}

// SetTeamSettings implements Store.
func (s *PostgresStore) SetTeamSettings(ctx context.Context, t TeamSettings, now time.Time) (TeamSettings, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO team_settings (singleton, require_totp, require_sso, updated_at) VALUES (true, $1, $2, $3) "+
			"ON CONFLICT (singleton) DO UPDATE SET require_totp = EXCLUDED.require_totp, require_sso = EXCLUDED.require_sso, "+
			"updated_at = EXCLUDED.updated_at", t.RequireTOTP, t.RequireSSO, now); err != nil {
			return err
		}
		if !t.RequireSSO {
			return nil
		}
		// Passwords stop working for everyone but the owner, so their
		// sessions begun with one end too.
		_, err := tx.Exec(ctx, "DELETE FROM sessions s USING users u WHERE u.id = s.user_id AND u.role <> 'owner' AND s.method = $1",
			SignInPassword)
		return err
	})
	t.UpdatedAt = &now
	return t, err
}
