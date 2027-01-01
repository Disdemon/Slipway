package api

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// Requests followed through the apps. See docs/adr/0122-following-a-request.md.

// listTraces answers GET /api/v1/projects/{project}/traces.
func (s *server) listTraces(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	q := controlplane.TraceQuery{Services: v["service"], Search: v.Get("q"), Failed: v.Get("failed") == "true"}
	switch v.Get("sort") {
	case "", "newest":
	case "slowest":
		q.Slowest = true
	default:
		writeError(w, http.StatusBadRequest, "sort is newest or slowest")
		return
	}
	for key, dst := range map[string]*time.Time{"since": &q.Since, "until": &q.Until} {
		if !readTime(w, key, v.Get(key), dst) {
			return
		}
	}
	for key, dst := range map[string]*int{"min_ms": &q.MinMillis, "limit": &q.Limit} {
		if raw := v.Get(key); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				writeError(w, http.StatusBadRequest, key+" is a whole number")
				return
			}
			*dst = n
		}
	}
	done, ok := s.searching(w, r)
	if !ok {
		return
	}
	defer done()
	found, err := s.cp.Traces(r.Context(), r.PathValue("project"), environment(r), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// getTrace answers GET /api/v1/projects/{project}/traces/{id}.
func (s *server) getTrace(w http.ResponseWriter, r *http.Request) {
	var at time.Time
	if !readTime(w, "at", r.URL.Query().Get("at"), &at) {
		return
	}
	done, ok := s.searching(w, r)
	if !ok {
		return
	}
	defer done()
	found, err := s.cp.Trace(r.Context(), r.PathValue("project"), environment(r), r.PathValue("id"), at)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// readTime reads a time from an address, if it has one. When it is not ok it
// has answered.
func readTime(w http.ResponseWriter, key, raw string, to *time.Time) bool {
	if raw == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, key+" is an RFC 3339 time, such as 2026-12-11T10:00:00Z")
		return false
	}
	*to = t
	return true
}

// searching takes one of the member's searches of what the servers keep,
// until done is called. When it is not ok it has answered.
func (s *server) searching(w http.ResponseWriter, r *http.Request) (done func(), ok bool) {
	done, wait, ok := s.logSearches.start(principalFrom(r.Context()).User.ID, time.Now())
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		writeError(w, http.StatusTooManyRequests, "too many searches at once; try again in a few seconds")
	}
	return done, ok
}
