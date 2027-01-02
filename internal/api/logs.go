package api

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/state"
)

// Stored logs and log drains. See docs/adr/0051-stored-logs.md.

// searchLogs answers GET .../logs/search?since=T&until=T&q=TEXT&field=F&source=S&limit=N.
// field may be given several times, as level=error or status>=500.
func (s *server) searchLogs(w http.ResponseWriter, r *http.Request) {
	q, done, ok := s.logQuery(w, r)
	if !ok {
		return
	}
	defer done()
	found, err := s.cp.SearchLogs(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// searchEnvironmentLogs answers GET /api/v1/projects/{project}/logs/search,
// for every service of the environment or those named by service.
func (s *server) searchEnvironmentLogs(w http.ResponseWriter, r *http.Request) {
	q, done, ok := s.logQuery(w, r)
	if !ok {
		return
	}
	defer done()
	found, err := s.cp.SearchEnvironmentLogs(r.Context(), r.PathValue("project"), environment(r), r.URL.Query()["service"], q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// environmentLogs answers GET /api/v1/projects/{project}/logs. after is
// repeated, as <service>@<time>.
func (s *server) environmentLogs(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	q := controlplane.EnvLogQuery{Services: v["service"], Search: v.Get("q"), After: map[string]string{}}
	if raw := v.Get("lines"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "lines is a positive number")
			return
		}
		q.Lines = n
	}
	for _, a := range v["after"] {
		name, at, _ := strings.Cut(a, "@")
		q.After[name] = at
	}
	out, err := s.cp.EnvironmentLogs(r.Context(), r.PathValue("project"), environment(r), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// logCounts answers GET .../logs/counts, which takes what a search does and
// says how many lines it has over time.
func (s *server) logCounts(w http.ResponseWriter, r *http.Request) {
	q, done, ok := s.logQuery(w, r)
	if !ok {
		return
	}
	defer done()
	found, err := s.cp.LogCounts(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// environmentLogCounts answers GET /api/v1/projects/{project}/logs/counts.
func (s *server) environmentLogCounts(w http.ResponseWriter, r *http.Request) {
	q, done, ok := s.logQuery(w, r)
	if !ok {
		return
	}
	defer done()
	found, err := s.cp.EnvironmentLogCounts(r.Context(), r.PathValue("project"), environment(r), r.URL.Query()["service"], q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// logQuery reads what to search for, and takes one of the member's searches
// until done is called. When it is not ok it has answered.
func (s *server) logQuery(w http.ResponseWriter, r *http.Request) (q controlplane.LogSearchQuery, done func(), ok bool) {
	v := r.URL.Query()
	q = controlplane.LogSearchQuery{Search: v.Get("q"), Source: v.Get("source"), Level: v.Get("level")}
	if q.Source == "all" {
		q.Source = ""
	}
	for key, dst := range map[string]*time.Time{"since": &q.Since, "until": &q.Until} {
		if raw := v.Get(key); raw != "" {
			t, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				writeError(w, http.StatusBadRequest, key+" is an RFC 3339 time, such as 2026-12-11T10:00:00Z")
				return q, nil, false
			}
			*dst = t
		}
	}
	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "limit is a positive number")
			return q, nil, false
		}
		q.Limit = n
	}
	for _, raw := range v["field"] {
		f, err := logstore.ParseFilter(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return q, nil, false
		}
		q.Fields = append(q.Fields, f)
	}
	done, wait, ok := s.logSearches.start(principalFrom(r.Context()).User.ID, time.Now())
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "too many log searches at once; try again in a few seconds")
		return q, nil, false
	}
	return q, done, true
}

func (s *server) getLogSettings(w http.ResponseWriter, r *http.Request) {
	view, err := s.cp.LogSettings(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// setLogSettings answers PUT /api/v1/log-settings, where every field is
// required, and PATCH, where what is left out stays as it is.
func (s *server) setLogSettings(w http.ResponseWriter, r *http.Request) {
	var req state.LogSettings
	if r.Method == http.MethodPatch {
		cur, err := s.cp.LogSettings(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		req = cur.LogSettings
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	view, err := s.cp.SetLogSettings(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) listLogDrains(w http.ResponseWriter, r *http.Request) {
	drains, err := s.cp.LogDrains(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"drains": drains})
}

func (s *server) addLogDrain(w http.ResponseWriter, r *http.Request) {
	var req controlplane.DrainRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	d, err := s.cp.AddLogDrain(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (s *server) deleteLogDrain(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteLogDrain(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) testLogDrain(w http.ResponseWriter, r *http.Request) {
	results, err := s.cp.TestLogDrain(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": results})
}
