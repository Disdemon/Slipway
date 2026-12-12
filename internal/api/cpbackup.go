package api

import "net/http"

// RecoveryKeyResponse is the answer to POST /api/v1/control-plane-backup/key:
// the recovery key, shown this once.
type RecoveryKeyResponse struct {
	RecoveryKey string `json:"recovery_key"`
}

func (s *server) getControlPlaneBackup(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.ControlPlaneBackup(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) newRecoveryKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.cp.EnableControlPlaneBackup(r.Context(), startedBy(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, RecoveryKeyResponse{RecoveryKey: key})
}

func (s *server) disableControlPlaneBackup(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DisableControlPlaneBackup(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) runControlPlaneBackup(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.StartControlPlaneBackup(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
