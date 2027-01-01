package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/auth"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeAuth) secondFactor(code string) error {
	switch {
	case !f.totp:
		return nil
	case code == "":
		return auth.ErrCodeRequired
	case code != "123456":
		return auth.ErrBadCode
	}
	return nil
}

func (f *fakeAuth) NewTOTP(u state.User, host string) (auth.TOTPSetup, error) {
	return auth.TOTPSetup{Secret: "SECRET", URI: "otpauth://totp/DokForge:" + u.Email + " (" + host + ")", QR: "<svg/>"}, nil
}

func (f *fakeAuth) EnableTOTP(_ context.Context, _ state.User, secret, code string) ([]string, error) {
	if f.totp {
		return nil, state.ErrConflict
	}
	if secret != "SECRET" || code != "123456" {
		return nil, auth.ErrBadCode
	}
	f.totp = true
	return []string{"aaaa-bbbb-cccc"}, nil
}

func (f *fakeAuth) DisableTOTP(_ context.Context, _ state.User, password, code string, _ auth.Client) error {
	if password != testPass {
		return auth.ErrInvalidCredentials
	}
	if err := f.secondFactor(code); err != nil {
		return err
	}
	f.totp = false
	return nil
}

func (f *fakeAuth) NewRecoveryCodes(_ context.Context, _ state.User, password, code string, _ auth.Client) ([]string, error) {
	if password != testPass {
		return nil, auth.ErrInvalidCredentials
	}
	if err := f.secondFactor(code); err != nil {
		return nil, err
	}
	return []string{"dddd-eeee-ffff"}, nil
}

func (f *fakeAuth) TOTPStatus(context.Context, state.User) (auth.TOTPStatus, error) {
	if !f.totp {
		return auth.TOTPStatus{}, nil
	}
	return auth.TOTPStatus{Enabled: true, RecoveryCodes: 10}, nil
}

func TestTOTPRoutes(t *testing.T) {
	fa := newFakeAuth()
	h := NewHandler(&fakeControlPlane{}, Options{Auth: fa})
	call := func(method, path, body string) (int, string) {
		t.Helper()
		rec := browser(t, h, method, path, body, testCookie, true)
		return rec.Code, rec.Body.String()
	}

	if code, body := call(http.MethodGet, "/api/v1/auth/totp", ""); code != http.StatusOK || body != `{"enabled":false,"recovery_codes":0}`+"\n" {
		t.Fatalf("status: %d %s", code, body)
	}
	if code, body := call(http.MethodPost, "/api/v1/auth/totp/setup", ""); code != http.StatusOK ||
		!strings.Contains(body, `"secret":"SECRET"`) || !strings.Contains(body, "me@example.com (dok.example.com)") {
		t.Fatalf("setup: %d %s", code, body)
	}
	if code, body := call(http.MethodPost, "/api/v1/auth/totp/enable", `{"secret":"SECRET","code":"999999"}`); code != http.StatusUnauthorized ||
		!strings.Contains(body, "wrong code") {
		t.Fatalf("enable, wrong code: %d %s", code, body)
	}
	if code, body := call(http.MethodPost, "/api/v1/auth/totp/enable", `{"secret":"SECRET","code":"123456"}`); code != http.StatusOK ||
		body != `{"recovery_codes":["aaaa-bbbb-cccc"]}`+"\n" {
		t.Fatalf("enable: %d %s", code, body)
	}
	if code, _ := call(http.MethodPost, "/api/v1/auth/totp/enable", `{"secret":"SECRET","code":"123456"}`); code != http.StatusConflict {
		t.Fatalf("enable twice: %d", code)
	}

	// Signing in: the right password without a code asks for one.
	login := func(body string) (int, string) {
		t.Helper()
		rec := browser(t, h, http.MethodPost, "/api/v1/auth/login", body, "", true)
		return rec.Code, rec.Body.String()
	}
	if code, body := login(`{"email":"me@example.com","password":"` + testPass + `"}`); code != http.StatusUnauthorized ||
		!strings.Contains(body, `"totp_required":true`) {
		t.Fatalf("login without code: %d %s", code, body)
	}
	if code, body := login(`{"email":"me@example.com","password":"wrong"}`); code != http.StatusUnauthorized || strings.Contains(body, "totp_required") {
		t.Fatalf("wrong password: %d %s", code, body)
	}
	if code, body := login(`{"email":"me@example.com","password":"` + testPass + `","code":"000000"}`); code != http.StatusUnauthorized ||
		strings.Contains(body, "totp_required") {
		t.Fatalf("wrong code: %d %s", code, body)
	}
	if code, body := login(`{"email":"me@example.com","password":"` + testPass + `","code":"123456"}`); code != http.StatusOK {
		t.Fatalf("login with code: %d %s", code, body)
	}
	rec := browser(t, h, http.MethodPost, "/api/v1/auth/tokens", `{"email":"me@example.com","password":"`+testPass+`","name":"cli"}`, "", false)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"totp_required":true`) {
		t.Fatalf("token without code: %d %s", rec.Code, rec.Body)
	}
	rec = browser(t, h, http.MethodPost, "/api/v1/auth/tokens", `{"email":"me@example.com","password":"`+testPass+`","code":"123456","name":"cli"}`, "", false)
	if rec.Code != http.StatusCreated {
		t.Fatalf("token with code: %d %s", rec.Code, rec.Body)
	}

	if code, body := call(http.MethodPost, "/api/v1/auth/totp/recovery-codes", `{"password":"`+testPass+`","code":"123456"}`); code != http.StatusOK ||
		!strings.Contains(body, "dddd-eeee-ffff") {
		t.Fatalf("new codes: %d %s", code, body)
	}
	if code, _ := call(http.MethodPost, "/api/v1/auth/totp/disable", `{"password":"wrong","code":"123456"}`); code != http.StatusUnauthorized {
		t.Fatalf("disable, wrong password: %d", code)
	}
	if code, _ := call(http.MethodPost, "/api/v1/auth/totp/disable", `{"password":"`+testPass+`","code":"123456"}`); code != http.StatusNoContent || fa.totp {
		t.Fatalf("disable: %d", code)
	}
}
