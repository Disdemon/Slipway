package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/cron"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) ListCronJobs(_ context.Context, project, env, service string) ([]controlplane.CronJobView, error) {
	f.cronEnv = env
	return []controlplane.CronJobView{{CronJob: state.CronJob{Name: "report", Schedule: "0 3 * * *", Timezone: "UTC", Enabled: true}}}, nil
}

func (f *fakeControlPlane) CreateCronJob(_ context.Context, project, env, service string, req controlplane.CronJobRequest) (controlplane.CronJobView, error) {
	if req.Schedule == "" {
		return controlplane.CronJobView{}, controlplane.ErrInvalidArgument
	}
	f.cronCreated = req
	return controlplane.CronJobView{CronJob: state.CronJob{Name: req.Name, Schedule: req.Schedule, Command: req.Command}}, nil
}

func (f *fakeControlPlane) UpdateCronJob(_ context.Context, project, env, service, name string, p controlplane.CronJobPatch) (controlplane.CronJobView, error) {
	f.cronPatched = p
	return controlplane.CronJobView{CronJob: state.CronJob{Name: name}}, nil
}

func (f *fakeControlPlane) DeleteCronJob(_ context.Context, project, env, service, name string) error {
	if name != "report" {
		return controlplane.ErrNotFound
	}
	f.cronDeleted = name
	return nil
}

func (f *fakeControlPlane) RunCronJob(_ context.Context, project, env, service, name string) (state.CronRun, error) {
	return state.CronRun{Number: 4, Trigger: state.CronManual, Status: state.CronQueued}, nil
}

func (f *fakeControlPlane) ListCronRuns(_ context.Context, project, env, service, name string) ([]state.CronRun, error) {
	return []state.CronRun{{Number: 3, Status: state.CronSucceeded}}, nil
}

func (f *fakeControlPlane) GetCronRun(_ context.Context, project, env, service, name string, number int) (state.CronRun, error) {
	return state.CronRun{Number: number, Status: state.CronFailed, Output: "boom\n"}, nil
}

func (f *fakeControlPlane) CronPreview(schedule, timezone string) ([]time.Time, error) {
	s, err := cron.Parse(schedule, timezone)
	if err != nil {
		return nil, controlplane.ErrInvalidArgument
	}
	return s.NextN(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), 2), nil
}

func TestCronRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	base := "/api/v1/projects/shop/services/web/crons"

	rec := serve(t, f, http.MethodGet, base+"?environment=staging", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"crons":[{"name":"report"`) || f.cronEnv != "staging" {
		t.Fatalf("list: %d %s (env %q)", rec.Code, rec.Body, f.cronEnv)
	}

	rec = serve(t, f, http.MethodPost, base, `{"name":"report","schedule":"0 3 * * *","command":"./report","retries":2}`)
	if rec.Code != http.StatusCreated || f.cronCreated.Retries != 2 || f.cronCreated.Command != "./report" {
		t.Fatalf("create: %d %s %+v", rec.Code, rec.Body, f.cronCreated)
	}
	if rec := serve(t, f, http.MethodPost, base, `{"name":"x","bogus":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}

	rec = serve(t, f, http.MethodPatch, base+"/report", `{"enabled":false}`)
	if rec.Code != http.StatusOK || f.cronPatched.Enabled == nil || *f.cronPatched.Enabled || f.cronPatched.Schedule != nil {
		t.Fatalf("patch: %d %s %+v", rec.Code, rec.Body, f.cronPatched)
	}

	if rec := serve(t, f, http.MethodPost, base+"/report/run", ""); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"number":4`) {
		t.Fatalf("run: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, base+"/report/runs", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"runs":[{"number":3`) {
		t.Fatalf("runs: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodGet, base+"/report/runs/7", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"output":"boom\n"`) {
		t.Fatalf("run 7: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, base+"/report/runs/x", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad number: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodDelete, base+"/report", ""); rec.Code != http.StatusNoContent || f.cronDeleted != "report" {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodDelete, base+"/other", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete other: %d", rec.Code)
	}
}

func TestCronPreview(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/api/v1/cron/preview?schedule=0+3+*+*+*&timezone=Europe/Berlin", "")
	var got struct {
		NextRuns []time.Time `json:"next_runs"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil || rec.Code != http.StatusOK || len(got.NextRuns) != 2 ||
		got.NextRuns[0].Hour() != 2 {
		t.Fatalf("preview: %d %v %v", rec.Code, got, err)
	}
	if rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/api/v1/cron/preview?schedule=nope", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad schedule: %d", rec.Code)
	}
}
