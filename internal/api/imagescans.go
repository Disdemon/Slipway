package api

import (
	"net/http"
	"strconv"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// Known holes in images: see docs/adr/0107-image-scanning.md.

// ImageScansView is the answer to GET /api/v1/image-scans.
type ImageScansView struct {
	state.ScanSettings
	Services []state.ServiceScan `json:"services"`
}

func (s *server) imageScans(w http.ResponseWriter, r *http.Request) {
	set, err := s.cp.ScanSettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	scans, err := s.cp.ImageScans(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	scans = reachable(r, scans, func(i state.ServiceScan) string { return i.Project })
	writeJSON(w, http.StatusOK, ImageScansView{ScanSettings: set, Services: append([]state.ServiceScan{}, scans...)})
}

func (s *server) setImageScans(w http.ResponseWriter, r *http.Request) {
	var req state.ScanSettings
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	set, err := s.cp.SetScanSettings(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

func (s *server) imageScan(w http.ResponseWriter, r *http.Request) {
	deploy := 0
	if q := r.URL.Query().Get("deploy"); q != "" {
		var err error
		if deploy, err = strconv.Atoi(q); err != nil || deploy < 1 {
			writeError(w, http.StatusBadRequest, "a deploy is a positive number")
			return
		}
	}
	s.answerScan(w, http.StatusOK, func() (controlplane.ImageScanView, error) {
		return s.cp.ImageScan(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), deploy)
	})
}

func (s *server) startImageScan(w http.ResponseWriter, r *http.Request) {
	s.answerScan(w, http.StatusAccepted, func() (controlplane.ImageScanView, error) {
		return s.cp.StartImageScan(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	})
}

func (s *server) acceptHoles(w http.ResponseWriter, r *http.Request) {
	var req controlplane.AcceptHoles
	if !decodeStrict(w, r, &req, 256<<10) {
		return
	}
	s.answerScan(w, http.StatusOK, func() (controlplane.ImageScanView, error) {
		return s.cp.AcceptHoles(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req)
	})
}

func (s *server) answerScan(w http.ResponseWriter, status int, get func() (controlplane.ImageScanView, error)) {
	v, err := get()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, status, v)
}
