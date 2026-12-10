package state

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestUsersSessionsAndTokens(t *testing.T) {
	s := openStore(t)
	if n, err := s.CountUsers(ctx); err != nil || n != 0 {
		t.Fatalf("count %d %v", n, err)
	}
	u, err := s.CreateUser(ctx, User{Email: " Owner@Example.com ", PasswordHash: "h1", CreatedAt: t0}, true)
	if err != nil || u.Email != "Owner@Example.com" || u.Role != RoleOwner {
		t.Fatalf("create: %+v %v", u, err)
	}
	if _, err := s.CreateUser(ctx, User{Email: "b@example.com", PasswordHash: "h", CreatedAt: t0}, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("second first user: %v", err)
	}
	if _, err := s.CreateUser(ctx, User{Email: "owner@example.COM", PasswordHash: "h", CreatedAt: t0}, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("same email: %v", err)
	}
	if _, err := s.CreateUser(ctx, User{Email: "nope", PasswordHash: "h", CreatedAt: t0}, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad email: %v", err)
	}
	if got, err := s.UserByEmail(ctx, "OWNER@example.com"); err != nil || got.ID != u.ID || got.PasswordHash != "h1" {
		t.Fatalf("by email: %+v %v", got, err)
	}

	// Sessions end when they expire or go unused.
	sid := []byte("session-1")
	if err := s.CreateSession(ctx, Session{ID: sid, UserID: u.ID, CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(30 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	idle := 7 * 24 * time.Hour
	got, sess, err := s.SessionUser(ctx, sid, t0.Add(time.Hour), idle)
	if err != nil || got.ID != u.ID || !sess.LastSeenAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("session: %+v %+v %v", got, sess, err)
	}
	if _, _, err := s.SessionUser(ctx, sid, t0.Add(time.Hour+idle), idle); !errors.Is(err, ErrNotFound) {
		t.Fatalf("idle session: %v", err)
	}
	if _, _, err := s.SessionUser(ctx, sid, t0.Add(2*time.Hour), idle); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an ended session must be gone: %v", err)
	}
	sid2 := []byte("session-2")
	_ = s.CreateSession(ctx, Session{ID: sid2, UserID: u.ID, CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(time.Hour)})
	if _, _, err := s.SessionUser(ctx, sid2, t0.Add(time.Hour), idle); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session: %v", err)
	}

	// Tokens.
	tok, err := s.CreateAPIToken(ctx, APIToken{UserID: u.ID, Name: " laptop ", Hash: []byte("hash-1"), Prefix: "slp_ab", CreatedAt: t0})
	if err != nil || tok.Name != "laptop" {
		t.Fatalf("token: %+v %v", tok, err)
	}
	if _, err := s.CreateAPIToken(ctx, APIToken{UserID: u.ID, Name: " ", Hash: []byte("h2"), CreatedAt: t0}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unnamed token: %v", err)
	}
	got, used, err := s.TokenUser(ctx, []byte("hash-1"), t0.Add(time.Minute))
	if err != nil || got.ID != u.ID || used.LastUsedAt == nil {
		t.Fatalf("token user: %+v %+v %v", got, used, err)
	}
	if _, _, err := s.TokenUser(ctx, []byte("other"), t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}
	list, err := s.ListAPITokens(ctx, u.ID)
	if err != nil || len(list) != 1 || list[0].LastUsedAt == nil || !bytes.Equal(list[0].Hash, []byte("hash-1")) {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := s.DeleteAPIToken(ctx, "usr_other", tok.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone else's token: %v", err)
	}

	// A new password ends every session and token.
	sid3 := []byte("session-3")
	_ = s.CreateSession(ctx, Session{ID: sid3, UserID: u.ID, CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(time.Hour)})
	if _, err := s.SetPassword(ctx, "owner@example.com", "h2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionUser(ctx, sid3, t0, idle); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session after a new password: %v", err)
	}
	if list, _ := s.ListAPITokens(ctx, u.ID); len(list) != 0 {
		t.Fatalf("tokens after a new password: %+v", list)
	}
	if _, err := s.SetPassword(ctx, "nobody@example.com", "h"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
}
