package api

import (
	"io"
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// brand answers GET /api/v1/brand, to anyone: the sign-in page shows it.
func (s *server) brand(w http.ResponseWriter, r *http.Request) {
	s.answerBrand(w, func() (state.Brand, error) { return s.cp.Brand(r.Context()) })
}

func (s *server) answerBrand(w http.ResponseWriter, get func() (state.Brand, error)) {
	b, err := get()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// SetBrandRequest is the body of PUT /api/v1/brand.
type SetBrandRequest struct {
	Name   string `json:"name"`
	Look   string `json:"look"`
	Accent string `json:"accent"`
}

func (s *server) setBrand(w http.ResponseWriter, r *http.Request) {
	var req SetBrandRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	s.answerBrand(w, func() (state.Brand, error) {
		return s.cp.SetBrand(r.Context(), state.Brand{Name: req.Name, Look: req.Look, Accent: req.Accent})
	})
}

// brandLogo answers GET /api/v1/brand/logo, to anyone. With the logo's name
// as v browsers keep it. An SVG may hold scripts and links: the policy has it
// run and load nothing, even opened on its own.
func (s *server) brandLogo(w http.ResponseWriter, r *http.Request) {
	l, err := s.cp.BrandLogo(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", l.Type)
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
	if r.URL.Query().Get("v") != "" {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	_, _ = w.Write(l.Data)
}

// setBrandLogo answers PUT /api/v1/brand/logo, whose body is the picture.
func (s *server) setBrandLogo(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, controlplane.MaxBrandLogo+1))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "a logo weighs at most 512 KB")
		return
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "send the picture as the body")
		return
	}
	s.answerBrand(w, func() (state.Brand, error) { return s.cp.SetBrandLogo(r.Context(), data) })
}

func (s *server) deleteBrandLogo(w http.ResponseWriter, r *http.Request) {
	s.answerBrand(w, func() (state.Brand, error) { return s.cp.SetBrandLogo(r.Context(), nil) })
}
