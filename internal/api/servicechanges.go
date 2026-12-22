package api

import (
	"net/http"

	"github.com/Disdemon/Slipway/internal/state"
)

// ServiceDomainRequest is the body of PUT .../services/{name}/domains/{host}:
// the container port the domain routes to, 80 when left out.
type ServiceDomainRequest struct {
	Port int `json:"port,omitempty"`
}

func (s *server) setServiceDomain(w http.ResponseWriter, r *http.Request) {
	var req ServiceDomainRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	v, err := s.cp.SetServiceDomain(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		state.Domain{Host: r.PathValue("host"), Port: req.Port})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) removeServiceDomain(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.RemoveServiceDomain(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.PathValue("host"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) freeDomain(w http.ResponseWriter, r *http.Request) {
	d, err := s.cp.FreeDomain(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// ImageRequest is the body of PUT .../services/{name}/image.
type ImageRequest struct {
	Image string `json:"image"`
}

func (s *server) setImage(w http.ResponseWriter, r *http.Request) {
	var req ImageRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	v, err := s.cp.SetImage(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Image)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
