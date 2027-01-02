package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/Disdemon/DokForge/internal/state"
)

// Two-factor sign-in with an authenticator app (TOTP, RFC 6238) and
// one-time recovery codes. See docs/adr/0022-totp.md.

var (
	// ErrCodeRequired is returned by a sign-in with the right password, but
	// no code, for an account with two-factor sign-in on.
	ErrCodeRequired = errors.New("enter the code from your authenticator app")
	// ErrBadCode is returned for a wrong, used or expired code.
	ErrBadCode = errors.New("wrong code; codes change every 30 seconds and work once")
)

const (
	totpPeriod   = 30 // seconds per code
	totpDigits   = 6
	totpSkew     = 1  // steps either side accepted, for clocks a little off
	secretBytes  = 20 // 160 bits, as RFC 4226 recommends
	recoveryN    = 10
	recoveryLen  = 12 // characters, in groups of four
	recoveryABC  = "abcdefghjkmnpqrstuvwxyz23456789"
	totpIssuer   = "DokForge"
	maxCodeInput = 64
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// TOTPSetup is a new secret for an authenticator app, not yet turned on:
// EnableTOTP turns it on once a code from the app proves it was added.
type TOTPSetup struct {
	// Secret is base32, as people type it into an app.
	Secret string `json:"secret"`
	// URI is the otpauth:// link the QR code holds.
	URI string `json:"uri"`
	// QR is an SVG of the QR code.
	QR string `json:"qr"`
}

// TOTPStatus is whether an account has two-factor sign-in on, and how many
// recovery codes it has left.
type TOTPStatus struct {
	Enabled       bool `json:"enabled"`
	RecoveryCodes int  `json:"recovery_codes"`
}

// NewTOTP makes a secret for u to add to an authenticator app. host names
// the server in the app, to tell several DokForge servers apart.
func (s *Service) NewTOTP(u state.User, host string) (TOTPSetup, error) {
	raw := make([]byte, secretBytes)
	if _, err := rand.Read(raw); err != nil {
		return TOTPSetup{}, err
	}
	secret := b32.EncodeToString(raw)
	account := u.Email
	if host != "" {
		account += " (" + host + ")"
	}
	q := url.Values{"secret": {secret}, "issuer": {totpIssuer}, "algorithm": {"SHA1"},
		"digits": {fmt.Sprint(totpDigits)}, "period": {fmt.Sprint(totpPeriod)}}
	uri := "otpauth://totp/" + url.PathEscape(totpIssuer+":"+account) + "?" + q.Encode()
	svg, err := qrSVG(uri)
	if err != nil {
		return TOTPSetup{}, err
	}
	return TOTPSetup{Secret: secret, URI: uri, QR: svg}, nil
}

// EnableTOTP turns two-factor sign-in on for u with a secret from NewTOTP,
// given a code from the app it was added to, and returns its recovery
// codes, which are shown this once.
func (s *Service) EnableTOTP(ctx context.Context, u state.User, secret, code string) ([]string, error) {
	raw, err := b32.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil || len(raw) != secretBytes {
		return nil, fmt.Errorf("%w: that is not a secret DokForge made; start the setup again", state.ErrInvalid)
	}
	if u.SignInMethod == state.SignInToken {
		// Whoever has a token could otherwise lock its member out.
		return nil, fmt.Errorf("%w: turn on two-factor sign-in in the dashboard; an API token cannot", ErrForbidden)
	}
	undo, err := s.attempt(codeLimit(u))
	if err != nil {
		return nil, err
	}
	step, ok := matchTOTP(raw, code, s.now())
	if !ok {
		return nil, ErrBadCode
	}
	undo()
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	if err := s.store.EnableTOTP(ctx, u.ID, raw, step, hashes); err != nil {
		return nil, err
	}
	s.log.Info("two-factor sign-in turned on", "email", u.Email)
	return codes, nil
}

// DisableTOTP turns two-factor sign-in off for u, given its password and a
// code (or a recovery code), so that a session left open is not enough.
func (s *Service) DisableTOTP(ctx context.Context, u state.User, password, code string, c Client) error {
	if err := s.reauth(ctx, u, password, code, c); err != nil {
		return err
	}
	if err := s.store.DisableTOTP(ctx, u.ID); err != nil {
		return err
	}
	s.log.Info("two-factor sign-in turned off", "email", u.Email)
	return nil
}

// NewRecoveryCodes replaces u's recovery codes, given its password and a
// code, and returns the new ones, shown this once.
func (s *Service) NewRecoveryCodes(ctx context.Context, u state.User, password, code string, c Client) ([]string, error) {
	if err := s.reauth(ctx, u, password, code, c); err != nil {
		return nil, err
	}
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	if err := s.store.SetRecoveryCodes(ctx, u.ID, hashes); err != nil {
		return nil, err
	}
	s.log.Info("new recovery codes made", "email", u.Email)
	return codes, nil
}

// TOTPStatus reports whether u has two-factor sign-in on.
func (s *Service) TOTPStatus(ctx context.Context, u state.User) (TOTPStatus, error) {
	if !u.TOTP {
		return TOTPStatus{}, nil
	}
	n, err := s.store.CountRecoveryCodes(ctx, u.ID)
	return TOTPStatus{Enabled: true, RecoveryCodes: n}, err
}

// reauth checks u's password and second factor again, for a change to the
// second factor itself.
func (s *Service) reauth(ctx context.Context, u state.User, password, code string, c Client) error {
	if !u.TOTP {
		return fmt.Errorf("%w: two-factor sign-in is off", state.ErrConflict)
	}
	undo, err := s.attempt(codeLimit(u))
	if err != nil {
		return err
	}
	ok, err := s.verify(ctx, u.PasswordHash, password)
	if err == nil && !ok {
		return ErrInvalidCredentials
	}
	undo()
	if err != nil {
		return err
	}
	return s.secondFactor(ctx, u, code, c)
}

// codeLimit counts a member's wrong codes, from anywhere. Who gets as far as a
// code knows the password.
func codeLimit(u state.User) limit { return limit{"code:" + u.ID, maxFailures} }

// secondFactor checks the code for a user who gave the right password:
// nothing when they have neither an authenticator app nor a passkey; else
// a code from the app, once per 30 seconds, or a recovery code, once.
// Without a code it fails with a *SecondFactorError, saying whether a
// passkey can confirm the sign-in instead (LoginWithPasskey).
func (s *Service) secondFactor(ctx context.Context, u state.User, code string, c Client) error {
	if !u.TOTP && u.Passkeys == 0 {
		return nil
	}
	code = strings.TrimSpace(code)
	if code == "" || !u.TOTP {
		return &SecondFactorError{TOTP: u.TOTP, Passkey: u.Passkeys > 0, userID: u.ID}
	}
	undo, err := s.attemptAs(ctx, u.Email, codeLimit(u), c)
	if err != nil {
		return err
	}
	if len(code) > maxCodeInput {
		return ErrBadCode
	}
	if step, ok := matchTOTP(u.TOTPSecret, code, s.now()); ok {
		fresh, err := s.store.UseTOTPStep(ctx, u.ID, step)
		if err != nil {
			return err
		}
		if fresh {
			undo()
			return nil
		}
	} else if norm := normalizeRecovery(code); norm != "" {
		used, err := s.store.UseRecoveryCode(ctx, u.ID, digest(norm))
		if err != nil {
			return err
		}
		if used {
			undo()
			s.log.Warn("signed in with a recovery code", "email", u.Email)
			return nil
		}
	}
	s.log.Info("wrong two-factor code", "email", u.Email, "address", c.Address)
	return ErrBadCode
}

// matchTOTP reports the step a six-digit code is right for, around now.
func matchTOTP(secret []byte, code string, now time.Time) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != totpDigits || strings.Trim(code, "0123456789") != "" {
		return 0, false
	}
	cur := now.Unix() / totpPeriod
	for d := int64(-totpSkew); d <= totpSkew; d++ {
		if hmac.Equal([]byte(totpCode(secret, cur+d)), []byte(code)) {
			return cur + d, true
		}
	}
	return 0, false
}

// totpCode is the code for a step (RFC 4226 section 5.3).
func totpCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", totpDigits, v%1_000_000)
}

// newRecoveryCodes makes codes such as 7kqm-x3rt-zp9a, and their hashes.
func newRecoveryCodes() ([]string, [][]byte, error) {
	codes := make([]string, recoveryN)
	hashes := make([][]byte, recoveryN)
	for i := range codes {
		b := make([]byte, recoveryLen)
		if _, err := rand.Read(b); err != nil {
			return nil, nil, err
		}
		var sb strings.Builder
		for j, c := range b {
			if j > 0 && j%4 == 0 {
				sb.WriteByte('-')
			}
			// 248 is the largest multiple of 31 below 256: unbiased.
			for c >= 248 {
				var one [1]byte
				if _, err := rand.Read(one[:]); err != nil {
					return nil, nil, err
				}
				c = one[0]
			}
			sb.WriteByte(recoveryABC[int(c)%len(recoveryABC)])
		}
		codes[i] = sb.String()
		hashes[i] = digest(normalizeRecovery(codes[i]))
	}
	return codes, hashes, nil
}

// normalizeRecovery turns what someone typed into a recovery code, without
// dashes, spaces or capitals, or "" when it cannot be one.
func normalizeRecovery(code string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(code) {
		switch {
		case r == '-' || r == ' ':
		case strings.ContainsRune(recoveryABC, r):
			sb.WriteRune(r)
		default:
			return ""
		}
	}
	if sb.Len() != recoveryLen {
		return ""
	}
	return sb.String()
}

// qrSVG draws text as a QR code, one square path, so it scales cleanly.
func qrSVG(text string) (string, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	const quiet = 4
	n := c.Size + 2*quiet
	// One rectangle per run of dark modules in a row.
	var path strings.Builder
	for y := range c.Size {
		for x := 0; x < c.Size; {
			if !c.Black(x, y) {
				x++
				continue
			}
			run := 1
			for x+run < c.Size && c.Black(x+run, y) {
				run++
			}
			fmt.Fprintf(&path, "M%d %dh%dv1h-%dz", x+quiet, y+quiet, run, run)
			x += run
		}
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`+
		`<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="%s"/></svg>`, n, n, n, n, path.String()), nil
}
