package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// The cron job routes; see docs/adr/0033-cron-jobs.md.

func (s *server) listCronJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.cp.ListCronJobs(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"crons": jobs})
}

func (s *server) createCronJob(w http.ResponseWriter, r *http.Request) {
	var req controlplane.CronJobRequest
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	job, err := s.cp.CreateCronJob(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, job)
}

func (s *server) updateCronJob(w http.ResponseWriter, r *http.Request) {
	var req controlplane.CronJobPatch
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	job, err := s.cp.UpdateCronJob(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.PathValue("job"), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *server) deleteCronJob(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteCronJob(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.PathValue("job")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) runCronJob(w http.ResponseWriter, r *http.Request) {
	run, err := s.cp.RunCronJob(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.PathValue("job"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, run)
}

func (s *server) listCronRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := s.cp.ListCronRuns(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.PathValue("job"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *server) getCronRun(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || n < 1 {
		writeError(w, http.StatusBadRequest, "a run is a positive number")
		return
	}
	run, err := s.cp.GetCronRun(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.PathValue("job"), n)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *server) cronPreview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	next, err := s.cp.CronPreview(q.Get("schedule"), q.Get("timezone"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if next == nil {
		next = []time.Time{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"next_runs": next})
}
