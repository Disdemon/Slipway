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
