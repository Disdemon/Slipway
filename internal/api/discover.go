package api

import "net/http"

// The searches of the Create box; each site apart, so that a slow one does
// not hold up the other.

func (s *server) findRepositories(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.FindRepositories(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) findImages(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.FindImages(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) imageTags(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.ImageTags(r.Context(), r.URL.Query().Get("image"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
