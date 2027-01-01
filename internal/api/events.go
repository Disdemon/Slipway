package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// Event stream timings (ADR-008). Tests shorten them.
var (
	eventHeartbeat = 25 * time.Second
	eventCoalesce  = 200 * time.Millisecond
)

// events serves GET /api/v1/events: a server-sent events stream of what
// changed. A burst of changes becomes one batch of distinct events.
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	sub := s.cp.Subscribe()
	defer sub.Close()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// Lift the server's write deadline, if any, for this long-lived response.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	send := func(name string, v any) bool {
		data, _ := json.Marshal(v)
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	// Retry quickly after a dropped connection, then say hello.
	_, _ = fmt.Fprint(w, "retry: 3000\n\n")
	if !send("hello", map[string]string{"user": principalFrom(r.Context()).User.Email}) {
		return
	}

	// A member limited to some projects hears only of those, and servers.
	u := principalFrom(r.Context()).User
	reach := func(e controlplane.Event) bool { return e.Project == "" || u.CanReach(e.Project) }
	heartbeat := time.NewTicker(eventHeartbeat)
	defer heartbeat.Stop()
	watch := time.NewTicker(recheck)
	defer watch.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-watch.C:
			now, ok := s.still(r, needView)
			if !ok {
				return
			}
			u = now
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case e := <-sub.C:
			if !reach(e) {
				continue
			}
			batch := []controlplane.Event{e}
			seen := map[controlplane.Event]bool{e: true}
			timer := time.NewTimer(eventCoalesce)
		collect:
			for {
				select {
				case e := <-sub.C:
					if reach(e) && !seen[e] && len(batch) < 100 {
						seen[e] = true
						batch = append(batch, e)
					}
				case <-timer.C:
					break collect
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}
			if sub.Dropped() {
				// Some events were lost: the client fetches everything.
				batch = []controlplane.Event{{Kind: "resync"}}
			}
			for _, e := range batch {
				if !send("change", e) {
					return
				}
			}
		}
	}
}
