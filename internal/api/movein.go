package api

import (
	"net/http"
	"time"

	"github.com/Disdemon/Slipway/internal/backup"
	"github.com/Disdemon/Slipway/internal/controlplane"
)

// Moving in from another platform: see docs/adr/0104-moving-in.md.

// moveInWait is how long reading a server or making an environment may take.
const moveInWait = 6 * time.Minute

func (s *server) readMoveIn(w http.ResponseWriter, r *http.Request) {
	var req controlplane.MoveInRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(moveInWait))
	out, err := s.cp.ReadMoveIn(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) makeMoveIn(w http.ResponseWriter, r *http.Request) {
	var req controlplane.MoveInMake
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(moveInWait))
	out, err := s.cp.MakeMoveIn(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// copyFrom starts copying a database from another server.
func (s *server) copyFrom(w http.ResponseWriter, r *http.Request) {
	var req backup.Source
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	d, err := s.cp.CopyFrom(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d)
}

func (s *server) copyOf(w http.ResponseWriter, r *http.Request) {
	d, err := s.cp.CopyOf(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// copyOld starts copying a service's data from the other platform on its
// server.
func (s *server) copyOld(w http.ResponseWriter, r *http.Request) {
	d, err := s.cp.CopyOld(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d)
}

// SwitchDomainRequest says who answers a domain on a shared server.
type SwitchDomainRequest struct {
	Host string `json:"host"`
	// Here is true for Slipway, and false for the other platform.
	Here bool `json:"here"`
}

func (s *server) switchDomain(w http.ResponseWriter, r *http.Request) {
	var req SwitchDomainRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	n, err := s.cp.SwitchDomain(r.Context(), r.PathValue("id"), req.Host, req.Here)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

// TakePortsRequest says who has ports 80 and 443 of a shared server.
type TakePortsRequest struct {
	// Take is true for Slipway, and false for the other platform.
	Take bool `json:"take"`
}

func (s *server) oldPlatform(w http.ResponseWriter, r *http.Request) {
	p, err := s.cp.OldPlatform(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// OldPlatformRequest says what becomes of the other platform on a shared
// server.
type OldPlatformRequest struct {
	// Do is off, on or delete.
	Do string `json:"do"`
	// Volumes are those that are deleted with it, and Folder is that the
	// platform's folder is too. Nothing else of its data goes.
	Volumes []string `json:"volumes,omitempty"`
	Folder  bool     `json:"folder,omitempty"`
}

func (s *server) changeOldPlatform(w http.ResponseWriter, r *http.Request) {
	var req OldPlatformRequest
	if !decodeStrict(w, r, &req, 1<<20) {
		return
	}
	p, err := s.cp.ChangeOldPlatform(r.Context(), r.PathValue("id"), req.Do, req.Volumes, req.Folder)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, p)
}

func (s *server) takePorts(w http.ResponseWriter, r *http.Request) {
	var req TakePortsRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	n, err := s.cp.TakePorts(r.Context(), r.PathValue("id"), req.Take)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, n)
}
