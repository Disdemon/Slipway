package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// Every project's deploys, backups and requests; see
// docs/adr/0099-everything.md.

// DeployPage is the body of GET /api/v1/deploys, and next the before= of the
// next older page, if there may be one.
type DeployPage struct {
	Deploys []state.DeployRecord `json:"deploys"`
	Next    *time.Time           `json:"next,omitempty"`
}

// BackupPage is the body of GET /api/v1/backups.
type BackupPage struct {
	Backups []state.BackupRecord `json:"backups"`
	Next    *time.Time           `json:"next,omitempty"`
}

// recordFilter reads environment, status, q, before and limit.
func recordFilter(w http.ResponseWriter, r *http.Request) (state.RecordFilter, bool) {
	q := r.URL.Query()
	f := state.RecordFilter{Environment: q.Get("environment"), Status: q.Get("status"), Query: q.Get("q"), Limit: 50}
	var err error
	if f.Before, err = timeParam(q.Get("before")); err != nil {
		writeError(w, http.StatusBadRequest, "before must be RFC 3339, such as 2026-12-13T09:00:00Z")
		return f, false
	}
	if l := q.Get("limit"); l != "" {
		if f.Limit, err = strconv.Atoi(l); err != nil || f.Limit < 1 || f.Limit > state.MaxRecords {
			writeError(w, http.StatusBadRequest, "limit must be 1 to 200")
			return f, false
		}
	}
	return f, true
}

func (s *server) allDeploys(w http.ResponseWriter, r *http.Request) {
	f, ok := recordFilter(w, r)
	if !ok {
		return
	}
	u := principalFrom(r.Context()).User
	list, err := s.cp.DeployRecords(r.Context(), u, r.URL.Query().Get("project"), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	page := DeployPage{Deploys: append([]state.DeployRecord{}, list...)}
	if len(list) == f.Limit {
		page.Next = &list[len(list)-1].CreatedAt
	}
	if state.RoleRank(u.Role) < state.RoleRank(state.RoleAdmin) {
		for i := range page.Deploys {
			page.Deploys[i].Actor = ""
		}
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *server) allBackups(w http.ResponseWriter, r *http.Request) {
	f, ok := recordFilter(w, r)
	if !ok {
		return
	}
	f.Kind = state.BackupKind(r.URL.Query().Get("kind"))
	list, err := s.cp.BackupRecords(r.Context(), principalFrom(r.Context()).User, r.URL.Query().Get("project"), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	page := BackupPage{Backups: append([]state.BackupRecord{}, list...)}
	if len(list) == f.Limit {
		page.Next = &list[len(list)-1].CreatedAt
	}
	writeJSON(w, http.StatusOK, page)
}

// newestBackups answers GET /api/v1/backups/newest: the newest that
// succeeded and the newest that failed of every service.
func (s *server) newestBackups(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.NewestBackups(r.Context(), principalFrom(r.Context()).User)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, BackupPage{Backups: append([]state.BackupRecord{}, list...)})
}

// RequestsNowList is the body of GET /api/v1/requests.
type RequestsNowList struct {
	Services []controlplane.RequestsNow `json:"services"`
}

func (s *server) requestsNow(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.RequestsNow(r.Context(), principalFrom(r.Context()).User)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RequestsNowList{Services: list})
}
