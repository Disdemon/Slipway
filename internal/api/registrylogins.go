package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// The routes of registry sign-ins; see docs/adr/0071-registry-sign-ins.md.

func (s *server) listRegistryLogins(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.RegistryLogins(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) saveRegistryLogin(w http.ResponseWriter, r *http.Request) {
	var req controlplane.RegistryLoginRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	l, err := s.cp.SaveRegistryLogin(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *server) deleteRegistryLogin(w http.ResponseWriter, r *http.Request) {
	address, err := s.cp.DeleteRegistryLogin(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	auditNoteFrom(r.Context()).set("address", address)
	w.WriteHeader(http.StatusNoContent)
}
