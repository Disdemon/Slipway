package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/Disdemon/DokForge/internal/workload"
)

// PreDeployRequest is the body of PUT .../services/{name}/pre-deploy. An
// empty command removes it. See docs/adr/0048-pre-deploy-command.md.
type PreDeployRequest struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

func (s *server) setPreDeploy(w http.ResponseWriter, r *http.Request) {
	var req PreDeployRequest
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	var p *workload.PreDeploy
	if strings.TrimSpace(req.Command) != "" {
		p = &workload.PreDeploy{Command: strings.TrimSpace(req.Command), TimeoutSeconds: req.TimeoutSeconds}
	}
	v, err := s.cp.SetPreDeploy(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), p)
	if err != nil {
		s.fail(w, err)
		return
	}
	noteHeld(r, v.ReviewChanges)
	writeJSON(w, http.StatusOK, v)
}

// deployNumber is the deploy a path names. ok is false once it has answered
// that it names none.
func deployNumber(w http.ResponseWriter, r *http.Request) (number int, ok bool) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 {
		writeError(w, http.StatusBadRequest, "a deploy is a positive number")
		return 0, false
	}
	return number, true
}

// getDeployOutput says what the container of a failed deploy wrote before it
// was removed.
func (s *server) getDeployOutput(w http.ResponseWriter, r *http.Request) {
	number, ok := deployNumber(w, r)
	if !ok {
		return
	}
	out, err := s.cp.GetDeployOutput(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), number)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) getPreDeployLog(w http.ResponseWriter, r *http.Request) {
	number, ok := deployNumber(w, r)
	if !ok {
		return
	}
	log, err := s.cp.GetPreDeployLog(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), number)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, log)
}
