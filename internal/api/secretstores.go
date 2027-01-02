package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// Outside secret stores: see docs/adr/0108-outside-secret-stores.md. What is
// connected, and how it goes, is part of GET .../shared.

func (s *server) setSecretStore(w http.ResponseWriter, r *http.Request) {
	var req controlplane.SetSecretStore
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	s.answerShared(w, func() (controlplane.SharedView, error) {
		return s.cp.SetSecretStore(r.Context(), r.PathValue("project"), environment(r), req)
	})
}

func (s *server) syncSecretStore(w http.ResponseWriter, r *http.Request) {
	s.answerShared(w, func() (controlplane.SharedView, error) {
		return s.cp.SyncSecretStore(r.Context(), r.PathValue("project"), environment(r))
	})
}

func (s *server) removeSecretStore(w http.ResponseWriter, r *http.Request) {
	s.answerShared(w, func() (controlplane.SharedView, error) {
		return s.cp.RemoveSecretStore(r.Context(), r.PathValue("project"), environment(r))
	})
}

func (s *server) answerShared(w http.ResponseWriter, do func() (controlplane.SharedView, error)) {
	v, err := do()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
