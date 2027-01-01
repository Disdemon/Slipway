package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/state"
)

// Changes held for review: see docs/adr/0065-reviewing-changes.md.

// holdable lets a request ask for its change to be held: with review=auto
// where the environment has changes reviewed, with review=always anywhere.
// Without it the change is deployed at once.
func holdable(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("review") {
		case "":
		case "auto":
			r = r.WithContext(state.WithHold(r.Context(), state.HoldAuto))
		case "always":
			r = r.WithContext(state.WithHold(r.Context(), state.HoldAlways))
		default:
			writeError(w, http.StatusBadRequest, "review is auto, always or left out")
			return
		}
		h(w, r)
	}
}

// noteHeld records in the audit log that a change was held.
func noteHeld(r *http.Request, review bool) {
	if state.Holding(r.Context(), review) {
		auditNoteFrom(r.Context()).set("held", true)
	}
}

func (s *server) heldChanges(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.HeldChanges(r.Context(), r.PathValue("project"), environment(r), r.URL.Query().Get("check") == "true")
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// DeployChangesRequest is the body of POST .../changes/deploy.
type DeployChangesRequest struct {
	// Revision is that of the review; when given, changes made since are
	// not deployed unseen.
	Revision string `json:"revision,omitempty"`
	Message  string `json:"message,omitempty"`
}

func (s *server) deployChanges(w http.ResponseWriter, r *http.Request) {
	var req DeployChangesRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	v, err := s.cp.DeployHeld(r.Context(), r.PathValue("project"), environment(r), req.Revision, req.Message)
	if err != nil {
		s.fail(w, err)
		return
	}
	names := []string{}
	for _, svc := range v.Services {
		for _, c := range svc.Changes {
			names = append(names, svc.Name+" "+c.ID)
		}
	}
	auditNoteFrom(r.Context()).set("changes", names)
	writeJSON(w, http.StatusOK, v)
}

// DiscardChangesRequest is the body of POST .../changes/discard. Empty, it
// discards all of them.
type DiscardChangesRequest struct {
	Service string `json:"service,omitempty"`
	// Shared is for the shared variables, in place of a service.
	Shared bool `json:"shared,omitempty"`
	// Change is one change's ID; without it all of the service's go.
	Change string `json:"change,omitempty"`
}

func (s *server) discardChanges(w http.ResponseWriter, r *http.Request) {
	var req DiscardChangesRequest
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	if req.Change != "" && req.Service == "" && !req.Shared {
		writeError(w, http.StatusBadRequest, "say which service the change is of")
		return
	}
	v, err := s.cp.DiscardHeld(r.Context(), r.PathValue("project"), environment(r),
		state.Discard{Service: req.Service, Shared: req.Shared, Change: req.Change})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// compareEnvironments says what the environment named from has that this one
// does not: see docs/adr/0066-copying-changes.md.
func (s *server) compareEnvironments(w http.ResponseWriter, r *http.Request) {
	from := r.URL.Query().Get("from")
	if from == "" {
		writeError(w, http.StatusBadRequest, "say which environment to compare with, as from")
		return
	}
	v, err := s.cp.CompareEnvironments(r.Context(), r.PathValue("project"), from, environment(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) copyChanges(w http.ResponseWriter, r *http.Request) {
	var req state.CopyRequest
	if !decodeStrict(w, r, &req, 1<<20) {
		return
	}
	if req.From == "" {
		writeError(w, http.StatusBadRequest, "say which environment to copy from")
		return
	}
	v, err := s.cp.CopyChanges(r.Context(), r.PathValue("project"), environment(r), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Names only: a secret's value is in the request.
	names := []string{}
	add := func(service string, shared bool, what string) {
		if shared {
			service = state.SharedName
		}
		names = append(names, service+" "+what)
	}
	for _, c := range req.Changes {
		add(c.Service, c.Shared, c.Change)
	}
	for _, c := range req.Secrets {
		add(c.Service, c.Shared, "variable:"+c.Name)
	}
	note := auditNoteFrom(r.Context())
	note.set("from", req.From)
	note.set("changes", names)
	note.set("new", req.New)
	if v.Waiting {
		note.set("held", true)
	}
	writeJSON(w, http.StatusOK, v)
}

// EnvironmentRequest is the body of PATCH .../environments/{environment}.
type EnvironmentRequest struct {
	ReviewChanges *bool `json:"review_changes"`
}

func (s *server) updateEnvironment(w http.ResponseWriter, r *http.Request) {
	var req EnvironmentRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.ReviewChanges == nil {
		writeError(w, http.StatusBadRequest, "give review_changes")
		return
	}
	if err := s.cp.SetReviewChanges(r.Context(), r.PathValue("project"), r.PathValue("environment"), *req.ReviewChanges); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
