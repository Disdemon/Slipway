package api

import "net/http"

// StartUpgradeRequest is the body of POST /api/v1/upgrade.
type StartUpgradeRequest struct {
	// Version is the release to upgrade to; empty means the latest.
	Version string `json:"version,omitempty"`
}

func (s *server) upgradeInfo(w http.ResponseWriter, r *http.Request) {
	info, err := s.cp.Upgrade(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *server) startUpgrade(w http.ResponseWriter, r *http.Request) {
	var req StartUpgradeRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	st, err := s.cp.StartUpgrade(r.Context(), req.Version, startedBy(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

func (s *server) upgradeServers(w http.ResponseWriter, r *http.Request) {
	st, err := s.cp.UpgradeServers(r.Context(), startedBy(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

// startedBy names who started an upgrade, for its status.
func startedBy(r *http.Request) string {
	p := principalFrom(r.Context())
	if p.Token != nil {
		return p.User.Email + " (token " + p.Token.Name + ")"
	}
	return p.User.Email
}
