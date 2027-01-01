package api

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/auth"
	"github.com/Disdemon/Slipway/internal/state"
)

// What anyone on the internet can send, and what slipd does about it. See
// docs/adr/0125-hardening-the-panel.md.

const (
	// strangerBody is the largest body slipd reads from who is not signed in,
	// besides webhooks.
	strangerBody = 64 << 10
	// Refused sign-ins the audit log keeps an hour, of one network and of all.
	// It is kept for a year, and anyone can fail to sign in.
	refusedEach = 30
	refusedAll  = 300

	// smallHook is a delivery that waits for no slot.
	smallHook = 256 << 10
	// hookSlots is how many larger ones are read at once.
	hookSlots = 6
	hookWait  = 10 * time.Second
)

// strangerRead is how long the body of a request may take to arrive, webhooks'
// too, until it is known who sent it.
var strangerRead = 30 * time.Second

// NewServer serves h, the API and what is beside it, and does not wait for
// ever for those who are not signed in.
func NewServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           hurryStrangers(h),
		ReadHeaderTimeout: 10 * time.Second,
		// Longer than the 2 minutes Caddy keeps a connection it does not use:
		// it must not send a request on one that is closing.
		IdleTimeout: 5 * time.Minute,
	}
}

// hurryStrangers gives the body of a request strangerRead to arrive. The limit
// is lifted once it has, and by noHurry. A request without a body gets none:
// there it would end what the request is answered with, such as the event
// stream.
func hurryStrangers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(strangerRead))
			hurried := *r
			hurried.Body = &hurriedBody{r.Body, w}
			r = &hurried
		}
		next.ServeHTTP(w, r)
	})
}

// noHurry lifts the limit of hurryStrangers: a member may take their time, as
// with source or a file that is uploaded.
func noHurry(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
}

type hurriedBody struct {
	io.ReadCloser
	w http.ResponseWriter
}

func (b *hurriedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		noHurry(b.w)
	}
	return n, err
}

// refusals counts the refused sign-ins written to the audit log.
type refusals struct {
	mu      sync.Mutex
	since   time.Time
	all     int
	each    map[string]int
	leftOut int
}

// room reports whether one more from this network is to be written, and how
// many were left out before it.
func (c *refusals) room(network string, now time.Time) (ok bool, leftOut int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.each == nil || now.Sub(c.since) >= time.Hour {
		c.since, c.all, c.each = now, 0, map[string]int{}
	}
	if c.all >= refusedAll || c.each[network] >= refusedEach {
		c.leftOut++
		return false, 0
	}
	c.all++
	c.each[network]++
	leftOut, c.leftOut = c.leftOut, 0
	return true, leftOut
}

// strangerDetails is what the audit log keeps of a request of someone who is
// not signed in: whose account it was for, and nothing else they wrote.
func strangerDetails(body any) any {
	m, _ := body.(map[string]any)
	if email, _ := m["email"].(string); email != "" {
		return map[string]any{"email": cut(email, 254)}
	}
	return nil
}

// cut returns at most the first n bytes of s, without half a character at the
// end.
func cut(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}

// hookBody reads a webhook's delivery. They may be large, and come from
// anyone: one for no webhook here is not read, and only so many large ones are
// at once, each for a while at most.
func (s *server) hookBody(w http.ResponseWriter, r *http.Request, kind, id string) ([]byte, bool) {
	if !s.cp.KnowsHook(r.Context(), kind, id) {
		writeError(w, http.StatusNotFound, "unknown webhook, or wrong signature")
		return nil, false
	}
	if r.ContentLength < 0 || r.ContentLength > smallHook {
		wait := time.NewTimer(hookWait)
		defer wait.Stop()
		select {
		case s.hooks <- struct{}{}:
			defer func() { <-s.hooks }()
		case <-wait.C:
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusServiceUnavailable, "too many deliveries at once; send it again in a minute")
			return nil, false
		case <-r.Context().Done():
			return nil, false
		}
	}
	// Lifted once it is read in full, and not before: net/http would wait for
	// the rest of one that stalled before it sends the answer.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(strangerRead))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookBody))
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &large):
		writeError(w, http.StatusRequestEntityTooLarge, "the payload is too large")
	case err != nil:
		writeError(w, http.StatusBadRequest, "the payload did not arrive in full")
	default:
		_ = rc.SetReadDeadline(time.Time{})
	}
	return body, err == nil
}

// recheck is how often a connection that stays open asks whether its member
// may still have it.
var recheck = 15 * time.Second

// still reports whether the member who made r may still do what needs n: they
// may have been removed, signed out, or given less since. It returns the
// member as they are now.
func (s *server) still(r *http.Request, n need) (state.User, bool) {
	p, err := s.authenticate(r)
	if err != nil {
		// Not being able to look is no reason to end it.
		return principalFrom(r.Context()).User, !errors.Is(err, auth.ErrUnauthenticated)
	}
	role, project := needRole[n], r.PathValue("project")
	ok := s.auth.Gate(p.User) == nil && state.RoleRank(p.User.Role) >= state.RoleRank(role) && (project == "" || p.User.CanReach(project))
	return p.User, ok
}
