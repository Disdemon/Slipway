package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

var (
	// ErrForbidden is returned when the signed-in member's role does not
	// allow what they asked for.
	ErrForbidden = errors.New("your role does not allow this")
	// ErrMustChangePassword is returned for everything but changing the
	// password while a member still has a temporary one.
	ErrMustChangePassword = errors.New("change your temporary password first")
	// ErrTOTPSetupRequired is returned for everything but setting up
	// two-factor sign-in when the team requires it and the member has none.
	ErrTOTPSetupRequired = errors.New("this team requires two-factor sign-in; set it up first")
)

// MemberStore is the part of the state store that managing members needs.
type MemberStore interface {
	UserByID(ctx context.Context, id string) (state.User, error)
	ListUsers(ctx context.Context) ([]state.User, error)
	UpdateMember(ctx context.Context, id string, m state.MemberUpdate) (state.User, error)
	SetMemberPassword(ctx context.Context, id, hash string, mustChange bool, keepSession []byte) (state.User, error)
	DeleteUser(ctx context.Context, id string) error
	TeamSettings(ctx context.Context) (state.TeamSettings, error)
	SetTeamSettings(ctx context.Context, t state.TeamSettings, now time.Time) (state.TeamSettings, error)
}

// NewMember is what an Admin gives to add a member.
type NewMember struct {
	Email string `json:"email"`
	// Password is temporary: the member changes it at first sign-in. With
	// none, the member signs in only with single sign-on.
	Password    string   `json:"password"`
	Role        string   `json:"role"`
	AllProjects bool     `json:"all_projects"`
	Projects    []string `json:"projects"`
}

// Gate returns why a signed-in member can do nothing yet but change their
// password or set up two-factor sign-in, or nil. A session begun with
// single sign-on or a passkey needs neither: the temporary password plays
// no part in it, and it meets the rule requiring two-factor sign-in. So
// does an API token of a member linked at a provider.
func (s *Service) Gate(u state.User) error {
	switch {
	case u.StrongSignIn():
	case u.MustChangePassword && u.HasPassword:
		return ErrMustChangePassword
	case !u.TOTP && u.Passkeys == 0 && s.RequireTOTP() && !(u.SignInMethod == state.SignInToken && len(u.SSO) > 0):
		return ErrTOTPSetupRequired
	}
	return nil
}

// RequireTOTP reports whether the team requires two-factor sign-in.
func (s *Service) RequireTOTP() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requireTOTP
}

// TeamSettings returns the rules for every member.
func (s *Service) TeamSettings(ctx context.Context) (state.TeamSettings, error) {
	return s.store.TeamSettings(ctx)
}

// SetTeamSettings changes the rules for every member. An Admin who turns
// on a rule must meet it already, so they cannot lock themselves out:
// two-factor sign-in needs an authenticator app or a passkey, and single
// sign-on needs a provider set up and, but for the owner, whose password
// keeps working, an account linked there or a passkey.
func (s *Service) SetTeamSettings(ctx context.Context, actor state.User, t state.TeamSettings) (state.TeamSettings, error) {
	if state.RoleRank(actor.Role) < state.RoleRank(state.RoleAdmin) {
		return state.TeamSettings{}, ErrForbidden
	}
	if t.RequireTOTP && !actor.TOTP && actor.Passkeys == 0 && !actor.StrongSignIn() {
		return state.TeamSettings{}, fmt.Errorf("%w: turn on two-factor sign-in or add a passkey for yourself first", state.ErrInvalid)
	}
	if t.RequireSSO && !s.RequireSSO() {
		ps, err := s.store.SSOProviders(ctx)
		if err != nil {
			return state.TeamSettings{}, err
		}
		switch {
		case len(ps) == 0:
			return state.TeamSettings{}, fmt.Errorf("%w: set up a single sign-on provider first", state.ErrInvalid)
		case actor.Role != state.RoleOwner && len(actor.SSO) == 0 && actor.Passkeys == 0:
			return state.TeamSettings{}, fmt.Errorf("%w: sign in with single sign-on or add a passkey yourself first, or your password would stop working", state.ErrInvalid)
		}
	}
	t, err := s.store.SetTeamSettings(ctx, t, s.now())
	if err != nil {
		return state.TeamSettings{}, err
	}
	s.mu.Lock()
	s.requireTOTP, s.requireSSO = t.RequireTOTP, t.RequireSSO
	s.mu.Unlock()
	return t, nil
}

// ListMembers lists every member.
func (s *Service) ListMembers(ctx context.Context) ([]state.User, error) {
	return s.store.ListUsers(ctx)
}

// mayManage checks that actor can manage a member with role, or give that
// role: Admins manage Developers and Viewers, and only the Owner manages
// Admins. Nobody manages the Owner, or themselves, here.
func mayManage(actor state.User, targetID, role string) error {
	switch {
	case state.RoleRank(actor.Role) < state.RoleRank(state.RoleAdmin):
		return ErrForbidden
	case targetID != "" && targetID == actor.ID:
		return fmt.Errorf("%w: you cannot change your own account here", state.ErrInvalid)
	case role == state.RoleOwner:
		return fmt.Errorf("%w: the owner cannot be changed", state.ErrInvalid)
	case role == state.RoleAdmin && actor.Role != state.RoleOwner:
		return fmt.Errorf("%w: only the owner manages Admins", ErrForbidden)
	}
	return nil
}

// target loads a member and checks actor may manage them.
func (s *Service) target(ctx context.Context, actor state.User, id string) (state.User, error) {
	if err := mayManage(actor, "", ""); err != nil {
		return state.User{}, err
	}
	u, err := s.store.UserByID(ctx, id)
	if err != nil {
		return state.User{}, err
	}
	return u, mayManage(actor, u.ID, u.Role)
}

// AddMember makes an account with a temporary password.
func (s *Service) AddMember(ctx context.Context, actor state.User, m NewMember) (state.User, error) {
	if m.Role == "" {
		m.Role = state.RoleDeveloper
	}
	if err := mayManage(actor, "", m.Role); err != nil {
		return state.User{}, err
	}
	if state.RoleRank(m.Role) == 0 {
		return state.User{}, fmt.Errorf("%w: %q is not a role; use admin, developer or viewer", state.ErrInvalid, m.Role)
	}
	if _, err := state.NormalizeEmail(m.Email); err != nil {
		return state.User{}, err
	}
	hash := ""
	if m.Password != "" {
		h, err := s.hash(m.Password)
		if err != nil {
			return state.User{}, fmt.Errorf("%w: %w", state.ErrInvalid, err)
		}
		hash = h
	} else if ps, err := s.store.SSOProviders(ctx); err != nil {
		return state.User{}, err
	} else if len(ps) == 0 {
		return state.User{}, fmt.Errorf("%w: give a temporary password, or set up single sign-on to add members without one", state.ErrInvalid)
	}
	u, err := s.store.CreateUser(ctx, state.User{Email: m.Email, PasswordHash: hash, Role: m.Role, CreatedAt: s.now(),
		MustChangePassword: hash != "", AllProjects: m.AllProjects, Projects: m.Projects}, false)
	if err != nil {
		return state.User{}, err
	}
	s.log.Info("member added", "email", u.Email, "role", u.Role, "by", actor.Email)
	return u, nil
}

// UpdateMember changes a member's role and project limits.
func (s *Service) UpdateMember(ctx context.Context, actor state.User, id string, m state.MemberUpdate) (state.User, error) {
	if _, err := s.target(ctx, actor, id); err != nil {
		return state.User{}, err
	}
	if err := mayManage(actor, id, m.Role); err != nil {
		return state.User{}, err
	}
	return s.store.UpdateMember(ctx, id, m)
}

// ResetMemberPassword gives a member a new temporary password, signing
// them out everywhere.
func (s *Service) ResetMemberPassword(ctx context.Context, actor state.User, id, password string) (state.User, error) {
	if _, err := s.target(ctx, actor, id); err != nil {
		return state.User{}, err
	}
	hash, err := s.hash(password)
	if err != nil {
		return state.User{}, fmt.Errorf("%w: %w", state.ErrInvalid, err)
	}
	return s.store.SetMemberPassword(ctx, id, hash, true, nil)
}

// ResetMemberTOTP turns off a member's two-factor sign-in and removes
// their passkeys, for one who lost their authenticator, recovery codes or
// passkeys.
func (s *Service) ResetMemberTOTP(ctx context.Context, actor state.User, id string) error {
	if _, err := s.target(ctx, actor, id); err != nil {
		return err
	}
	if err := s.store.DeletePasskeys(ctx, id); err != nil {
		return err
	}
	return s.store.DisableTOTP(ctx, id)
}

// RemoveMember deletes a member's account, sessions and tokens.
func (s *Service) RemoveMember(ctx context.Context, actor state.User, id string) error {
	if _, err := s.target(ctx, actor, id); err != nil {
		return err
	}
	return s.store.DeleteUser(ctx, id)
}

// ChangePassword sets a member's own password, given the current one. It
// ends their other sessions and revokes their tokens; the session with the
// cookie given stays.
func (s *Service) ChangePassword(ctx context.Context, u state.User, current, password, cookie string, c Client) (state.User, error) {
	if !u.HasPassword {
		return state.User{}, fmt.Errorf("%w: you sign in with single sign-on or a passkey; an Admin can give you a password", state.ErrInvalid)
	}
	undo, err := s.attemptAs(ctx, u.Email, emailLimit(u.Email), c)
	if err != nil {
		return state.User{}, err
	}
	ok, err := s.verify(ctx, u.PasswordHash, current)
	if err != nil {
		undo()
		return state.User{}, err
	}
	if !ok {
		return state.User{}, fmt.Errorf("%w: the current password is wrong", state.ErrInvalid)
	}
	undo()
	if current == password {
		return state.User{}, fmt.Errorf("%w: choose a password different from the current one", state.ErrInvalid)
	}
	hash, err := s.hash(password)
	if err != nil {
		return state.User{}, fmt.Errorf("%w: %w", state.ErrInvalid, err)
	}
	var keep []byte
	if cookie != "" {
		keep = digest(cookie)
	}
	nu, err := s.store.SetMemberPassword(ctx, u.ID, hash, false, keep)
	if err == nil {
		s.log.Info("password changed", "email", u.Email)
	}
	return nu, err
}
