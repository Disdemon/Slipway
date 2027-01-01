package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// The project timeline; see docs/adr/0043-project-timeline.md.

// TimelinePage is the body of GET .../timeline: events newest first, and the
// before= that lists the next older page, if there may be one.
type TimelinePage struct {
	Events []state.TimelineEvent `json:"events"`
	Next   *time.Time            `json:"next,omitempty"`
}

// timeline answers GET /api/v1/projects/{project}/timeline, filtered by
// environment, service, since or range (1h, 6h, 24h, 7d), before and limit.
func (s *server) timeline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := state.TimelineFilter{Environment: q.Get("environment"), Service: q.Get("service"), Limit: 100}
	var err error
	if f.Since, err = timeParam(q.Get("since")); err != nil {
		writeError(w, http.StatusBadRequest, "since must be RFC 3339, such as 2026-12-13T09:00:00Z")
		return
	}
	if f.Before, err = timeParam(q.Get("before")); err != nil {
		writeError(w, http.StatusBadRequest, "before must be RFC 3339, such as 2026-12-13T09:00:00Z")
		return
	}
	if rng := q.Get("range"); rng != "" {
		if f.Since, err = s.cp.SinceRange(rng); err != nil {
			s.fail(w, err)
			return
		}
		f.Limit = state.MaxTimeline
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > state.MaxTimeline {
			writeError(w, http.StatusBadRequest, "limit must be 1 to 500")
			return
		}
		f.Limit = n
	}
	events, err := s.cp.Timeline(r.Context(), r.PathValue("project"), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	page := TimelinePage{Events: forViewer(r, events)}
	if len(events) == f.Limit && len(events) > 0 {
		next := events[len(events)-1].At
		page.Next = &next
	}
	writeJSON(w, http.StatusOK, page)
}

// nodeTimeline answers GET /api/v1/nodes/{id}/timeline?range=, for the
// markers on a server's charts.
func (s *server) nodeTimeline(w http.ResponseWriter, r *http.Request) {
	events, err := s.cp.NodeTimeline(r.Context(), r.PathValue("id"), r.URL.Query().Get("range"))
	if err != nil {
		s.fail(w, err)
		return
	}
	events = reachable(r, events, func(e state.TimelineEvent) string { return e.Project })
	writeJSON(w, http.StatusOK, TimelinePage{Events: forViewer(r, events)})
}

// forViewer leaves who made each change, and from where, to admins.
func forViewer(r *http.Request, events []state.TimelineEvent) []state.TimelineEvent {
	if events == nil {
		return []state.TimelineEvent{}
	}
	if u := principalFrom(r.Context()).User; state.RoleRank(u.Role) >= state.RoleRank(state.RoleAdmin) {
		return events
	}
	for i := range events {
		events[i].Actor, events[i].Address = "", ""
	}
	return events
}

func timeParam(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, v)
}
