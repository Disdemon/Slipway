package api

import (
	"net/http"
	"strconv"
	"time"
)

func (s *server) deployLink(w http.ResponseWriter, r *http.Request) {
	l, err := s.cp.DeployLink(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *server) newDeployLink(w http.ResponseWriter, r *http.Request) {
	l, err := s.cp.NewDeployLink(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, l)
}

func (s *server) deleteDeployLink(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteDeployLink(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// useDeployLink deploys the service a deploy link belongs to. The link is
// all it takes, so only a POST does it: chat apps and mail scanners open
// every link they see. See docs/adr/0067-deploy-links.md.
func (s *server) useDeployLink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "this is a deploy link: send a POST request to it to deploy, such as with curl -X POST")
		return
	}
	res := s.cp.UseDeployLink(r.Context(), r.PathValue("id"), r.PathValue("secret"), r.URL.Query().Get("tag"), clientOf(r).Address)
	if res.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(res.RetryAfter/time.Second)+1))
	}
	writeJSON(w, res.Status, res)
}
