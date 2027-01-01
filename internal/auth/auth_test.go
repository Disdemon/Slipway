package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/pgtest"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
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
	// Another address of the same IPv6 network is the same visitor.
	if _, err := s.attempt(addressLimit(Client{Address: "2001:db8:1:2::1"})); err != nil {
		t.Fatal(err)
	}
	if n := Network("2001:db8:1:2:3:4:5:6"); n != Network("2001:db8:1:2::1") || n == Network("2001:db8:1:3::1") || Network("::ffff:10.0.0.2") != "10.0.0.2" {
		t.Errorf("network %s", n)
	}
	// Elsewhere the right password still works.
	home := Client{Address: "10.0.0.3"}
	if _, err := s.Login(ctx, "me@example.com", pw, "", home); err != nil {
		t.Fatalf("other address: %v", err)
	}
	// Many addresses use up the email's own limit, but keep nobody out where
	// they have signed in before.
	for i := maxFailures; i < maxEmailFailures; i++ {
		if _, err := s.attempt(emailLimit("Me@example.com")); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, err := s.Login(ctx, "me@example.com", pw, "", Client{Address: "10.0.0.4"}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("a new address: %v", err)
	}
	if _, err := s.Login(ctx, "me@example.com", pw, "", home); err != nil {
		t.Fatalf("a known address: %v", err)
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
	tok, err := s.TokenForPassword(ctx, "me@example.com", pw, "", "dok on laptop", Client{})
	if err != nil || !strings.HasPrefix(tok.Secret, TokenPrefix) || !strings.HasPrefix(tok.Secret, tok.Prefix) {
		t.Fatalf("token: %+v %v", tok, err)
	}
	u, got, err := s.FromToken(ctx, tok.Secret)
	if err != nil || u.Email != "me@example.com" || got.ID != tok.ID {
		t.Fatalf("from token: %+v %+v %v", u, got, err)
	}
	for _, bad := range []string{"", "dok_nope", tok.Secret[len(TokenPrefix):]} {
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

// Guesses sent all at once do not get past the limit together.
func TestGuessesAtOnceAreLimited(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	if _, err := s.CreateUser(ctx, "me@example.com", pw, true); err != nil {
		t.Fatal(err)
	}
	var wrong, limited atomic.Int32
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			switch _, err := s.Login(ctx, "me@example.com", "wrong password!", "", Client{Address: "10.0.0.2"}); {
			case errors.Is(err, ErrInvalidCredentials):
				wrong.Add(1)
			case errors.Is(err, ErrRateLimited):
				limited.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if wrong.Load() != maxFailures || limited.Load() != 40-maxFailures {
		t.Errorf("%d were checked and %d limited", wrong.Load(), limited.Load())
	}
}

func TestOpenSignInsMakeRoom(t *testing.T) {
	now := time.Now()
	type flow struct {
		from string
		ends time.Time
	}
	of := func(f flow) (string, time.Time) { return f.from, f.ends }
	open := map[string]flow{"old": {"a", now}, "theirs": {"b", now.Add(time.Second)}}
	for i := range maxOpenEach + 5 {
		makeRoom(open, now, "a", of)
		open[strconv.Itoa(i)] = flow{"a", now.Add(time.Minute + time.Duration(i))}
	}
	if _, ok := open["theirs"]; !ok || len(open) != maxOpenEach+1 {
		t.Errorf("%d are open, theirs %v", len(open), ok)
	}
	for _, gone := range []string{"old", "0", "4"} {
		if _, ok := open[gone]; ok {
			t.Errorf("%s is still open", gone)
		}
	}
}

// A token cannot put its member's account behind a second factor they do not
// have.
func TestTokensCannotTurnOnTOTP(t *testing.T) {
	s, _ := newService(t)
	u := state.User{ID: "u", Email: "me@example.com", SignInMethod: state.SignInToken}
	setup, err := s.NewTOTP(u, "DokForge")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnableTOTP(t.Context(), u, setup.Secret, "000000"); !errors.Is(err, ErrForbidden) {
		t.Error(err)
	}
}
