package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/auth"
	"github.com/Disdemon/DokForge/internal/state"
)

// need is the least a route asks of the signed-in member (ADR-031).
type need int

const (
	// needSignedIn is any member, even one who must first change a
	// temporary password or set up two-factor sign-in.
	needSignedIn need = iota
	// needView is any member: Viewers and up.
	needView
	// needDeploy is Developers and up: shipping apps.
	needDeploy
	// needAdmin is Admins and the Owner: servers, members, settings.
	needAdmin
)

var needRole = map[need]string{needView: state.RoleViewer, needDeploy: state.RoleDeveloper, needAdmin: state.RoleAdmin}

// allow refuses a request the member's role, project limits or pending
// password change or two-factor setup do not allow. A project out of
// reach answers as if it did not exist.
func (s *server) allow(n need, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := principalFrom(r.Context()).User
		if n > needSignedIn {
			if err := s.auth.Gate(u); err != nil {
				gateFail(w, err)
				return
			}
		}
		if role := needRole[n]; role != "" && state.RoleRank(u.Role) < state.RoleRank(role) {
			writeError(w, http.StatusForbidden, forbidden(u, role))
			return
		}
		if project := r.PathValue("project"); project != "" && !u.CanReach(project) {
			writeError(w, http.StatusNotFound, fmt.Sprintf("project %s does not exist", project))
			return
		}
		h(w, r)
	}
}

func forbidden(u state.User, role string) string {
	switch role {
	case state.RoleAdmin:
		return fmt.Sprintf("only Admins can do this, and you are a %s", roleTitle(u.Role))
	default:
		return "Viewers can look but not change anything; ask an Admin to make you a Developer"
	}
}

func roleTitle(role string) string {
	if role == "" {
		return role
	}
	return strings.ToUpper(role[:1]) + role[1:]
}

// reachable keeps the items of a list whose project the member can reach.
// An item with no project is kept.
func reachable[T any](r *http.Request, list []T, project func(T) string) []T {
	u := principalFrom(r.Context()).User
	if !u.Limited() {
		return list
	}
	out := make([]T, 0, len(list))
	for _, x := range list {
		if p := project(x); p == "" || u.CanReach(p) {
			out = append(out, x)
		}
	}
	return out
}

// gateFail answers a request from a member who must change their password
// or set up two-factor sign-in first. Gate says which.
func gateFail(w http.ResponseWriter, err error) {
	gate := "password"
	if errors.Is(err, auth.ErrTOTPSetupRequired) {
		gate = "totp"
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error(), "gate": gate})
}

// memberFail answers a failed change to a member.
func (s *server) memberFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, state.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such member")
	default:
		s.authFail(w, err)
	}
}

func (s *server) listMembers(w http.ResponseWriter, r *http.Request) {
	list, err := s.auth.ListMembers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": list})
}

func (s *server) addMember(w http.ResponseWriter, r *http.Request) {
	var req auth.NewMember
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	u, err := s.auth.AddMember(r.Context(), principalFrom(r.Context()).User, req)
	if err != nil {
		s.memberFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, u)
}

// MemberRequest is the body of PUT /api/v1/members/{id}, and of PATCH, where
// what is left out stays as it is.
type MemberRequest struct {
	Role        string   `json:"role"`
	AllProjects bool     `json:"all_projects"`
	Projects    []string `json:"projects"`
}

func (s *server) updateMember(w http.ResponseWriter, r *http.Request) {
	var req MemberRequest
	var projects []string
	if r.Method == http.MethodPatch {
		list, err := s.auth.ListMembers(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		i := slices.IndexFunc(list, func(u state.User) bool { return u.ID == r.PathValue("id") })
		if i < 0 {
			writeError(w, http.StatusNotFound, "no such member")
			return
		}
		req, projects = MemberRequest{Role: list[i].Role, AllProjects: list[i].AllProjects}, list[i].Projects
	}
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	if req.Projects == nil {
		req.Projects = projects
	}
	u, err := s.auth.UpdateMember(r.Context(), principalFrom(r.Context()).User, r.PathValue("id"),
		state.MemberUpdate{Role: req.Role, AllProjects: req.AllProjects, Projects: req.Projects})
	if err != nil {
		s.memberFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// PasswordRequest is the body of POST /api/v1/members/{id}/password: a new
// temporary password.
type PasswordRequest struct {
	Password string `json:"password"`
}

func (s *server) resetMemberPassword(w http.ResponseWriter, r *http.Request) {
	var req PasswordRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	u, err := s.auth.ResetMemberPassword(r.Context(), principalFrom(r.Context()).User, r.PathValue("id"), req.Password)
	if err != nil {
		s.memberFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (s *server) resetMemberTOTP(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.ResetMemberTOTP(r.Context(), principalFrom(r.Context()).User, r.PathValue("id")); err != nil {
		s.memberFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) removeMember(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.RemoveMember(r.Context(), principalFrom(r.Context()).User, r.PathValue("id")); err != nil {
		s.memberFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) teamSettings(w http.ResponseWriter, r *http.Request) {
	t, err := s.auth.TeamSettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// TeamSettingsRequest is the body of PUT /api/v1/team; a rule left out
// stays as it is.
type TeamSettingsRequest struct {
	RequireTOTP *bool `json:"require_totp"`
	RequireSSO  *bool `json:"require_sso"`
}

func (s *server) setTeamSettings(w http.ResponseWriter, r *http.Request) {
	var req TeamSettingsRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	cur, err := s.auth.TeamSettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	next := state.TeamSettings{RequireTOTP: cur.RequireTOTP, RequireSSO: cur.RequireSSO}
	if req.RequireTOTP != nil {
		next.RequireTOTP = *req.RequireTOTP
	}
	if req.RequireSSO != nil {
		next.RequireSSO = *req.RequireSSO
	}
	t, err := s.auth.SetTeamSettings(r.Context(), principalFrom(r.Context()).User, next)
	if err != nil {
		s.memberFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// ChangePasswordRequest is the body of POST /api/v1/auth/password.
type ChangePasswordRequest struct {
	// CurrentPassword's name keeps it out of the audit log, as every field
	// named like a password is.
	CurrentPassword string `json:"current_password"`
	Password        string `json:"password"`
}

// changePassword sets the signed-in member's own password. The session it
// came from stays signed in; others end, and API tokens are revoked.
func (s *server) changePassword(w http.ResponseWriter, r *http.Request) {
	var req ChangePasswordRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	p := principalFrom(r.Context())
	u, err := s.auth.ChangePassword(r.Context(), p.User, req.CurrentPassword, req.Password, p.Cookie, clientOf(r))
	if err != nil {
		s.authFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.sessionView(u))
}
