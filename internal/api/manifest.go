package api

import (
	"errors"
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// dokforge.toml, uploaded source and eject. See
// docs/adr/0020-dokforge-toml.md.

// uploadSource takes a gzipped tar archive of source for dok up.
func (s *server) uploadSource(w http.ResponseWriter, r *http.Request) {
	body := http.MaxBytesReader(w, r.Body, controlplane.MaxSourceSize+1)
	info, err := s.cp.UploadSource(r.Context(), body)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, http.StatusRequestEntityTooLarge, "the source is larger than the most a server takes, gzipped; leave out what the build does not need with .dokforgeignore")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

// exportManifest writes an environment as a dokforge.toml.
func (s *server) exportManifest(w http.ResponseWriter, r *http.Request) {
	content, err := s.cp.ExportManifest(r.Context(), r.PathValue("project"), environment(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": content})
}

// EjectRequest is the body of POST /api/v1/projects/{project}/eject.
type EjectRequest struct {
	Environment string `json:"environment,omitempty"`
	// WithSecrets puts the secrets' values in the .env.
	WithSecrets bool `json:"with_secrets,omitempty"`
}

func (s *server) eject(w http.ResponseWriter, r *http.Request) {
	var req EjectRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	if u := principalFrom(r.Context()).User; req.WithSecrets && state.RoleRank(u.Role) < state.RoleRank(state.RoleAdmin) {
		writeError(w, http.StatusForbidden, "only Admins can read secret values; eject without them")
		return
	}
	out, err := s.cp.Eject(r.Context(), r.PathValue("project"), req.Environment, req.WithSecrets)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
