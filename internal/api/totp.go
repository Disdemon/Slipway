package api

import (
	"net"
	"net/http"
)

// Two-factor sign-in. See docs/adr/0022-totp.md.

func (s *server) totpStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.auth.TOTPStatus(r.Context(), principalFrom(r.Context()).User)
	if err != nil {
		s.authFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// totpSetup makes a secret to add to an authenticator app. Nothing changes
// until totpEnable gets a code from the app.
func (s *server) totpSetup(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	setup, err := s.auth.NewTOTP(principalFrom(r.Context()).User, host)
	if err != nil {
		s.authFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, setup)
}

// TOTPEnableRequest is the body of POST /api/v1/auth/totp/enable: the
// secret from setup and a code from the app it was added to.
type TOTPEnableRequest struct {
	Secret string `json:"secret"`
	Code   string `json:"code"`
}

// RecoveryCodesResponse holds new recovery codes, shown this once.
type RecoveryCodesResponse struct {
	RecoveryCodes []string `json:"recovery_codes"`
}

func (s *server) totpEnable(w http.ResponseWriter, r *http.Request) {
	var req TOTPEnableRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	codes, err := s.auth.EnableTOTP(r.Context(), principalFrom(r.Context()).User, req.Secret, req.Code)
	if err != nil {
		s.authFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RecoveryCodesResponse{RecoveryCodes: codes})
}

// TOTPConfirmRequest is the body of POST /api/v1/auth/totp/disable and
// /recovery-codes: the password and a code (or a recovery code) again, so a
// session left open cannot change the second factor.
type TOTPConfirmRequest struct {
	Password string `json:"password"`
	Code     string `json:"code"`
}

func (s *server) totpDisable(w http.ResponseWriter, r *http.Request) {
	var req TOTPConfirmRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	if err := s.auth.DisableTOTP(r.Context(), principalFrom(r.Context()).User, req.Password, req.Code, clientOf(r)); err != nil {
		s.authFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) totpRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	var req TOTPConfirmRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	codes, err := s.auth.NewRecoveryCodes(r.Context(), principalFrom(r.Context()).User, req.Password, req.Code, clientOf(r))
	if err != nil {
		s.authFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RecoveryCodesResponse{RecoveryCodes: codes})
}
