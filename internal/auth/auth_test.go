package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/pgtest"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/state/statetest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

const pw = "correct horse battery"

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword(pw)
	if err != nil || !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("%q %v", h, err)
	}
	if ok, err := VerifyPassword(h, pw); !ok || err != nil {
		t.Fatalf("right password: %v %v", ok, err)
	}
	if ok, _ := VerifyPassword(h, pw+"!"); ok {
		t.Fatal("wrong password accepted")
	}
	if h2, _ := HashPassword(pw); h2 == h {
		t.Fatal("hashes are not salted")
	}
	if _, err := HashPassword("short"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("short password: %v", err)
	}
	for _, bad := range []string{"", "$bcrypt$x", "$argon2id$v=19$m=99999999,t=3,p=4$AAAA$AAAA"} {
		if ok, err := VerifyPassword(bad, pw); ok || err == nil {
			t.Errorf("%q: %v %v", bad, ok, err)
		}
	}
}

func newService(t *testing.T) (*Service, *time.Time) {
	t.Helper()
	s, err := New(context.Background(), statetest.Open(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	return s, &now
}

func TestSetupLoginAndSessions(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	if !s.SetupNeeded() || len(s.setupCode) != 11 {
		t.Fatalf("setup code %q", s.setupCode)
	}
	c := Client{Address: "10.0.0.1", UserAgent: "test\xff"}
	if _, err := s.Setup(ctx, "WRONG-CODE0", "me@example.com", pw, c); !errors.Is(err, ErrBadSetupCode) {
		t.Fatalf("wrong code: %v", err)
	}
	if _, err := s.Setup(ctx, s.setupCode, "me@example.com", "short", c); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("short password: %v", err)
	}
	ns, err := s.Setup(ctx, strings.ToLower(s.setupCode), "me@example.com", pw, c)
	if err != nil || ns.Cookie == "" || ns.User.Email != "me@example.com" {
		t.Fatalf("setup: %+v %v", ns, err)
	}
	if s.SetupNeeded() {
		t.Fatal("setup still needed")
	}
	if _, err := s.Setup(ctx, "ANY", "x@example.com", pw, c); !errors.Is(err, ErrSetupDone) {
		t.Fatalf("second setup: %v", err)
	}
	if u, err := s.FromSession(ctx, ns.Cookie); err != nil || u.ID != ns.User.ID {
		t.Fatalf("session: %+v %v", u, err)
	}

	if _, err := s.Login(ctx, "ME@example.com", "wrong password!", "", c); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := s.Login(ctx, "nobody@example.com", pw, "", c); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown email: %v", err)
	}
	ls, err := s.Login(ctx, "ME@example.com", pw, "", c)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Logout(ctx, ls.Cookie); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FromSession(ctx, ls.Cookie); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("after logout: %v", err)
	}
	*now = now.Add(SessionIdle + time.Minute)
	if _, err := s.FromSession(ctx, ns.Cookie); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("idle session: %v", err)
	}
}

func TestFailedSignInsAreLimited(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	if _, err := s.CreateUser(ctx, "me@example.com", pw, true); err != nil {
		t.Fatal(err)
	}
	c := Client{Address: "10.0.0.2"}
	for i := 0; i < maxFailures; i++ {
		if _, err := s.Login(ctx, "me@example.com", "wrong password!", "", c); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, err := s.Login(ctx, "me@example.com", pw, "", c); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("after %d failures: %v", maxFailures, err)
	}
	// The email is limited from other addresses too.
	if _, err := s.Login(ctx, "me@example.com", pw, "", Client{Address: "10.0.0.3"}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("other address: %v", err)
	}
	*now = now.Add(failureWindow + time.Second)
	if _, err := s.Login(ctx, "me@example.com", pw, "", c); err != nil {
		t.Fatalf("after the window: %v", err)
	}
}

func TestTokens(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	if _, err := s.CreateUser(ctx, "me@example.com", pw, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TokenForPassword(ctx, "me@example.com", "wrong password!", "", "cli", Client{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	tok, err := s.TokenForPassword(ctx, "me@example.com", pw, "", "slip on laptop", Client{})
	if err != nil || !strings.HasPrefix(tok.Secret, TokenPrefix) || !strings.HasPrefix(tok.Secret, tok.Prefix) {
		t.Fatalf("token: %+v %v", tok, err)
	}
	u, got, err := s.FromToken(ctx, tok.Secret)
	if err != nil || u.Email != "me@example.com" || got.ID != tok.ID {
		t.Fatalf("from token: %+v %+v %v", u, got, err)
	}
	for _, bad := range []string{"", "slp_nope", tok.Secret[len(TokenPrefix):]} {
		if _, _, err := s.FromToken(ctx, bad); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if list, err := s.ListTokens(ctx, u); err != nil || len(list) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := s.RevokeToken(ctx, u, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FromToken(ctx, tok.Secret); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("revoked: %v", err)
	}

	// A new password ends sessions and tokens.
	tok2, _ := s.CreateToken(ctx, u, TokenSpec{Name: "ci"})
	if _, err := s.SetPassword(ctx, "me@example.com", pw+" again"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FromToken(ctx, tok2.Secret); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("token after a new password: %v", err)
	}
}
