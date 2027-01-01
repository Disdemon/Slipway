package auth

import (
	"context"
	"encoding/base32"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

// RFC 6238 appendix B, SHA-1, cut to six digits.
func TestTOTPCode(t *testing.T) {
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 20000000000: "353130"} {
		if got := totpCode(secret, unix/totpPeriod); got != want {
			t.Errorf("at %d: %s, want %s", unix, got, want)
		}
	}
	now := time.Unix(1111111109, 0)
	for code, ok := range map[string]bool{"081804": true, " 081 804 ": true, "081805": false, "81804": false, "abcdef": false} {
		if _, got := matchTOTP(secret, code, now); got != ok {
			t.Errorf("%q: %v", code, got)
		}
	}
	// A code from the step before or after still works; two away does not.
	if _, ok := matchTOTP(secret, totpCode(secret, now.Unix()/totpPeriod-1), now); !ok {
		t.Error("previous step refused")
	}
	if _, ok := matchTOTP(secret, totpCode(secret, now.Unix()/totpPeriod+2), now); ok {
		t.Error("two steps ahead accepted")
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, hashes, err := newRecoveryCodes()
	if err != nil || len(codes) != recoveryN || len(hashes) != recoveryN {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if len(c) != 14 || c[4] != '-' || c[9] != '-' || seen[c] {
			t.Fatalf("code %q", c)
		}
		seen[c] = true
		if string(digest(normalizeRecovery(strings.ToUpper(strings.ReplaceAll(c, "-", " "))))) != string(hashes[i]) {
			t.Fatalf("%q does not match its hash typed another way", c)
		}
	}
	for _, bad := range []string{"", "123456", "abcd-efgh-ijk!", "abcd-efgh-ijkm-n"} {
		if normalizeRecovery(bad) != "" {
			t.Errorf("%q taken for a recovery code", bad)
		}
	}
}

func TestTwoFactorSignIn(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	if _, err := s.CreateUser(ctx, "me@example.com", pw, true); err != nil {
		t.Fatal(err)
	}
	user := func() state.User {
		t.Helper()
		u, err := s.store.UserByEmail(ctx, "me@example.com")
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	c := Client{Address: "10.0.0.1"}

	setup, err := s.NewTOTP(user(), "slipway.example.com")
	if err != nil || len(setup.Secret) != 32 || !strings.HasPrefix(setup.URI, "otpauth://totp/Slipway:me@example.com%20%28slipway.example.com%29?") ||
		!strings.Contains(setup.URI, "issuer=Slipway") || !strings.Contains(setup.URI, "secret="+setup.Secret) {
		t.Fatalf("setup %q %q %v", setup.Secret, setup.URI, err)
	}
	if !strings.HasPrefix(setup.QR, "<svg") || !strings.HasSuffix(setup.QR, "</svg>") || len(setup.QR) > 30_000 {
		t.Fatalf("QR code of %d bytes", len(setup.QR))
	}
	raw, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup.Secret)
	code := func() string { return totpCode(raw, now.Unix()/totpPeriod) }

	// Turning it on takes a code from the app.
	wrong := "000000"
	if code() == wrong {
		wrong = "111111"
	}
	if _, err := s.EnableTOTP(ctx, user(), setup.Secret, wrong); !errors.Is(err, ErrBadCode) {
		t.Fatalf("wrong code: %v", err)
	}
	if _, err := s.EnableTOTP(ctx, user(), "not base32!", code()); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("bad secret: %v", err)
	}
	recovery, err := s.EnableTOTP(ctx, user(), strings.ToLower(setup.Secret), code())
	if err != nil || len(recovery) != 10 || !user().TOTP {
		t.Fatalf("enable: %v %v", recovery, err)
	}
	if _, err := s.EnableTOTP(ctx, user(), setup.Secret, code()); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("enable twice: %v", err)
	}

	// Sign-in needs the code, and each code works once: the one that
	// turned it on is spent.
	if _, err := s.Login(ctx, "me@example.com", pw, "", c); !errors.Is(err, ErrCodeRequired) {
		t.Fatalf("no code: %v", err)
	}
	if _, err := s.Login(ctx, "me@example.com", "wrong password!", code(), c); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password, right code: %v", err)
	}
	if _, err := s.Login(ctx, "me@example.com", pw, code(), c); !errors.Is(err, ErrBadCode) {
		t.Fatalf("spent code: %v", err)
	}
	*now = now.Add(totpPeriod * time.Second)
	if _, err := s.Login(ctx, "me@example.com", pw, code(), c); err != nil {
		t.Fatalf("right code: %v", err)
	}
	if _, err := s.Login(ctx, "me@example.com", pw, code(), c); !errors.Is(err, ErrBadCode) {
		t.Fatalf("code used twice: %v", err)
	}

	// A recovery code, however it is typed, works once.
	typed := strings.ToUpper(strings.ReplaceAll(recovery[0], "-", " "))
	if _, err := s.Login(ctx, "me@example.com", pw, typed, c); err != nil {
		t.Fatalf("recovery code: %v", err)
	}
	if _, err := s.Login(ctx, "me@example.com", pw, recovery[0], c); !errors.Is(err, ErrBadCode) {
		t.Fatalf("recovery code used twice: %v", err)
	}
	if st, err := s.TOTPStatus(ctx, user()); err != nil || st != (TOTPStatus{Enabled: true, RecoveryCodes: 9}) {
		t.Fatalf("status %+v %v", st, err)
	}

	// slip login asks for the code too.
	*now = now.Add(totpPeriod * time.Second)
	if _, err := s.TokenForPassword(ctx, "me@example.com", pw, "", "cli", c); !errors.Is(err, ErrCodeRequired) {
		t.Fatalf("token without code: %v", err)
	}
	if _, err := s.TokenForPassword(ctx, "me@example.com", pw, code(), "cli", c); err != nil {
		t.Fatalf("token: %v", err)
	}

	// New recovery codes need the password and a code; the old ones stop.
	*now = now.Add(totpPeriod * time.Second)
	if _, err := s.NewRecoveryCodes(ctx, user(), "wrong password!", code(), Client{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("new codes, wrong password: %v", err)
	}
	fresh, err := s.NewRecoveryCodes(ctx, user(), pw, recovery[1], Client{})
	if err != nil || len(fresh) != 10 {
		t.Fatalf("new codes: %v", err)
	}
	if _, err := s.Login(ctx, "me@example.com", pw, recovery[2], c); !errors.Is(err, ErrBadCode) {
		t.Fatalf("old recovery code: %v", err)
	}

	// Turning it off needs the password and a code.
	if err := s.DisableTOTP(ctx, user(), pw, "", Client{}); !errors.Is(err, ErrCodeRequired) {
		t.Fatalf("disable without code: %v", err)
	}
	if err := s.DisableTOTP(ctx, user(), pw, code(), Client{}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if user().TOTP {
		t.Fatal("still on")
	}
	if _, err := s.Login(ctx, "me@example.com", pw, "", c); err != nil {
		t.Fatalf("sign-in after turning it off: %v", err)
	}
	if err := s.DisableTOTP(ctx, user(), pw, code(), Client{}); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("disable twice: %v", err)
	}
}
