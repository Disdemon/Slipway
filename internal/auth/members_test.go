package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
)

func TestMembers(t *testing.T) {
	ctx := context.Background()
	store := statetest.Open(t)
	s, err := New(ctx, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateProject(ctx, "shop", s.now()); err != nil {
		t.Fatal(err)
	}
	c := Client{Address: "10.0.0.9"}
	owner, err := s.CreateUser(ctx, "owner@example.com", pw, true)
	if err != nil || owner.Role != state.RoleOwner {
		t.Fatalf("owner %+v %v", owner, err)
	}

	// Only the owner adds Admins; Admins add Developers and Viewers.
	admin, err := s.AddMember(ctx, owner, NewMember{Email: "admin@example.com", Password: "temporary one 1", Role: state.RoleAdmin})
	if err != nil || !admin.MustChangePassword || !admin.AllProjects {
		t.Fatalf("admin %+v %v", admin, err)
	}
	if _, err := s.AddMember(ctx, admin, NewMember{Email: "a2@example.com", Password: "temporary one 1", Role: state.RoleAdmin}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an Admin added an Admin: %v", err)
	}
	if _, err := s.AddMember(ctx, admin, NewMember{Email: "o2@example.com", Password: "temporary one 1", Role: state.RoleOwner}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("a second owner: %v", err)
	}
	if _, err := s.AddMember(ctx, admin, NewMember{Email: "x@example.com", Password: "temporary one 1", Role: "root"}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("an unknown role: %v", err)
	}
	if _, err := s.AddMember(ctx, admin, NewMember{Email: "x@example.com", Password: "temporary one 1", Role: state.RoleViewer,
		Projects: []string{"nope"}}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("an unknown project: %v", err)
	}
	dev, err := s.AddMember(ctx, admin, NewMember{Email: "dev@example.com", Password: "temporary one 1", Role: state.RoleDeveloper,
		Projects: []string{"shop", "shop"}})
	if err != nil || dev.AllProjects || len(dev.Projects) != 1 || !dev.CanReach("shop") || dev.CanReach("default") {
		t.Fatalf("limited developer %+v %v", dev, err)
	}
	if _, err := s.AddMember(ctx, admin, NewMember{Email: "DEV@example.com", Password: "temporary one 1"}); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("the same email twice: %v", err)
	}

	// The new member signs in, but can do nothing until they change the
	// temporary password; dok login refuses until then.
	ns, err := s.Login(ctx, "dev@example.com", "temporary one 1", "", c)
	if err != nil || !errors.Is(s.Gate(ns.User), ErrMustChangePassword) {
		t.Fatalf("login %+v %v", ns.User, err)
	}
	if _, err := s.TokenForPassword(ctx, "dev@example.com", "temporary one 1", "", "cli", c); !errors.Is(err, ErrMustChangePassword) {
		t.Fatalf("token with a temporary password: %v", err)
	}
	if _, err := s.ChangePassword(ctx, ns.User, "temporary one 1", "temporary one 1", ns.Cookie, c); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("the same password again: %v", err)
	}
	other, _ := s.Login(ctx, "dev@example.com", "temporary one 1", "", c)
	changed, err := s.ChangePassword(ctx, ns.User, "temporary one 1", "my own password", ns.Cookie, c)
	if err != nil || changed.MustChangePassword || s.Gate(changed) != nil {
		t.Fatalf("change %+v %v", changed, err)
	}
	if _, err := s.FromSession(ctx, ns.Cookie); err != nil {
		t.Fatalf("the session that changed it ended: %v", err)
	}
	if _, err := s.FromSession(ctx, other.Cookie); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("another session survived: %v", err)
	}

	// Roles and limits change; nobody changes the owner or themselves.
	if _, err := s.UpdateMember(ctx, admin, owner.ID, state.MemberUpdate{Role: state.RoleViewer, AllProjects: true}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("an Admin changed the owner: %v", err)
	}
	if _, err := s.UpdateMember(ctx, admin, admin.ID, state.MemberUpdate{Role: state.RoleViewer, AllProjects: true}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("an Admin changed themselves: %v", err)
	}
	if _, err := s.UpdateMember(ctx, admin, dev.ID, state.MemberUpdate{Role: state.RoleAdmin}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an Admin made an Admin: %v", err)
	}
	if _, err := s.UpdateMember(ctx, dev, admin.ID, state.MemberUpdate{Role: state.RoleViewer, AllProjects: true}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a Developer changed someone: %v", err)
	}
	if _, err := s.UpdateMember(ctx, admin, dev.ID, state.MemberUpdate{Role: state.RoleViewer}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("limited to no projects: %v", err)
	}
	viewer, err := s.UpdateMember(ctx, admin, dev.ID, state.MemberUpdate{Role: state.RoleViewer, AllProjects: true})
	if err != nil || viewer.Role != state.RoleViewer || !viewer.AllProjects || len(viewer.Projects) != 0 {
		t.Fatalf("viewer %+v %v", viewer, err)
	}
	if _, err := s.UpdateMember(ctx, admin, owner.ID, state.MemberUpdate{Role: state.RoleOwner}); err == nil {
		t.Fatal("made someone owner")
	}
	if a2, err := s.UpdateMember(ctx, owner, admin.ID, state.MemberUpdate{Role: state.RoleDeveloper, Projects: []string{"shop"}}); err != nil || !a2.Limited() {
		t.Fatalf("the owner demoted an Admin: %+v %v", a2, err)
	}
	admin, _ = s.store.UserByID(ctx, admin.ID)
	if _, err := s.AddMember(ctx, admin, NewMember{Email: "y@example.com", Password: "temporary one 1", Role: state.RoleViewer}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a demoted Admin still adds members: %v", err)
	}
	admin, _ = s.UpdateMember(ctx, owner, admin.ID, state.MemberUpdate{Role: state.RoleAdmin})
	if !admin.AllProjects || len(admin.Projects) != 0 {
		t.Fatalf("an Admin is limited: %+v", admin)
	}

	// A reset password is temporary again and signs the member out.
	if _, err := s.ResetMemberPassword(ctx, admin, viewer.ID, "temporary two 2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FromSession(ctx, ns.Cookie); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("still signed in after a reset: %v", err)
	}
	if u, _ := s.store.UserByID(ctx, viewer.ID); !u.MustChangePassword {
		t.Fatal("a reset password is not temporary")
	}

	// The team can require two-factor sign-in, once the Admin has it.
	if _, err := s.SetTeamSettings(ctx, admin, state.TeamSettings{RequireTOTP: true}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("required two-factor without having it: %v", err)
	}
	admin.TOTP, admin.MustChangePassword = true, false
	if _, err := s.SetTeamSettings(ctx, viewer, state.TeamSettings{RequireTOTP: true}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a Viewer set the rule: %v", err)
	}
	if _, err := s.SetTeamSettings(ctx, admin, state.TeamSettings{RequireTOTP: true}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.Gate(owner), ErrTOTPSetupRequired) || s.Gate(admin) != nil {
		t.Fatal("the rule is not kept")
	}
	if s2, _ := New(ctx, store, nil); !s2.RequireTOTP() {
		t.Fatal("the rule is not read back at start")
	}

	// Members leave; the owner stays.
	if err := s.RemoveMember(ctx, admin, owner.ID); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("removed the owner: %v", err)
	}
	if err := s.RemoveMember(ctx, admin, viewer.ID); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListMembers(ctx)
	if err != nil || len(list) != 2 || list[0].ID != owner.ID || list[1].LastSeenAt != nil {
		t.Fatalf("members %+v %v", list, err)
	}
}
