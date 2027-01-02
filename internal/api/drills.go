package api

import (
	"net/http"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// The restore drill and point-in-time recovery routes; see
// docs/adr/0042-restore-drills-and-pitr.md.

// DrillRequest is the body of POST .../services/{name}/drills: the backup
// to drill, or 0 (or no body) for the newest that succeeded.
type DrillRequest struct {
	Backup int `json:"backup,omitempty"`
}

func (s *server) drillNow(w http.ResponseWriter, r *http.Request) {
	var req DrillRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	b, err := s.cp.DrillNow(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Backup)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, b)
}

// DrillSettingsRequest is the body of PUT .../services/{name}/drill, and of
// PATCH, where what is left out stays as it is.
type DrillSettingsRequest struct {
	Schedule string `json:"schedule,omitempty"`
	At       string `json:"at,omitempty"`
	Check    string `json:"check,omitempty"`
}

func (s *server) setDrill(w http.ResponseWriter, r *http.Request) {
	var req DrillSettingsRequest
	if r.Method == http.MethodPatch {
		svc, err := s.cp.GetService(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
		if err != nil {
			s.fail(w, err)
			return
		}
		cur := svc.DrillSettings()
		req = DrillSettingsRequest{Schedule: cur.Schedule, At: cur.At, Check: cur.Check}
	}
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	view, err := s.cp.SetDrill(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		state.DrillSettings{Schedule: req.Schedule, At: req.At, Check: req.Check})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) getPITR(w http.ResponseWriter, r *http.Request) {
	view, err := s.cp.PITR(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// PITRRequest is the body of PUT .../services/{name}/pitr: on or off, and
// how many days back it can recover to.
type PITRRequest struct {
	On   bool `json:"on"`
	Keep int  `json:"keep,omitempty"`
}

func (s *server) setPITR(w http.ResponseWriter, r *http.Request) {
	var req PITRRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	var p *state.PITRSettings
	if req.On {
		p = &state.PITRSettings{Keep: req.Keep}
	} else if req.Keep != 0 {
		writeError(w, http.StatusBadRequest, "keep needs point-in-time recovery on")
		return
	}
	view, err := s.cp.SetPITR(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), p)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// PITRRestoreRequest is the body of POST .../services/{name}/pitr/restore.
type PITRRestoreRequest struct {
	// Name is the new database's; empty picks one.
	Name string `json:"name,omitempty"`
	// Time is when to restore to, in RFC 3339; empty for the newest.
	Time string `json:"time,omitempty"`
}

func (s *server) restoreToTime(w http.ResponseWriter, r *http.Request) {
	var req PITRRestoreRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	in := controlplane.PITRRestoreRequest{Name: req.Name}
	if req.Time != "" {
		t, err := time.Parse(time.RFC3339, req.Time)
		if err != nil {
			writeError(w, http.StatusBadRequest, "time must be RFC 3339, such as 2026-12-13T09:41:00Z")
			return
		}
		in.Time = &t
	}
	view, err := s.cp.RestoreToTime(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

// SwitchResponse names the services a switch pointed at the database.
type SwitchResponse struct {
	Switched []string `json:"switched"`
}

func (s *server) switchDatabase(w http.ResponseWriter, r *http.Request) {
	switched, err := s.cp.SwitchDatabase(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, SwitchResponse{Switched: switched})
}
