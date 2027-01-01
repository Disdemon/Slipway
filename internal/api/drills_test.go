package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) DrillNow(_ context.Context, project, env, name string, number int) (state.Backup, error) {
	if name != "db" {
		return state.Backup{}, controlplane.ErrNotFound
	}
	f.drilled = number
	return state.Backup{Number: 4, Kind: state.KindDrill, RestoreOf: max(number, 1), Status: state.BackupQueued}, nil
}

func (f *fakeControlPlane) SetDrill(_ context.Context, project, env, name string, d state.DrillSettings) (controlplane.ServiceView, error) {
	if d.Schedule == "hourly" {
		return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
	}
	f.drill = &d
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) PITR(_ context.Context, project, env, name string) (controlplane.PITRView, error) {
	from := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	until := from.Add(72 * time.Hour)
	return controlplane.PITRView{On: true, Keep: 7, PITRStatus: state.PITRStatus{From: &from, Until: &until, Segments: 12}}, nil
}

func (f *fakeControlPlane) SetPITR(_ context.Context, project, env, name string, p *state.PITRSettings) (controlplane.ServiceView, error) {
	f.pitrSet, f.pitr = true, p
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) RestoreToTime(_ context.Context, project, env, name string, req controlplane.PITRRestoreRequest) (controlplane.ServiceView, error) {
	f.pitrRestore = &req
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) SwitchDatabase(_ context.Context, project, env, name string) ([]string, error) {
	f.switched = name
	return []string{"web", "worker"}, nil
}

func TestDrillRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/drills", "")
	if rec.Code != http.StatusAccepted || f.drilled != 0 {
		t.Fatalf("drill newest: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/drills", `{"backup":3}`); rec.Code != http.StatusAccepted || f.drilled != 3 {
		t.Fatalf("drill #3: %d %d", rec.Code, f.drilled)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/drills", `{"number":3}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	rec = serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/db/drill", `{"schedule":"weekly","at":"03:30","check":"SELECT count(*) FROM orders"}`)
	if rec.Code != http.StatusOK || f.drill == nil || *f.drill != (state.DrillSettings{Schedule: "weekly", At: "03:30", Check: "SELECT count(*) FROM orders"}) {
		t.Fatalf("settings: %d %+v", rec.Code, f.drill)
	}
	if rec = serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/db/drill", `{"schedule":"hourly"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad schedule: %d", rec.Code)
	}
}

func TestPITRRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/db/pitr", "")
	var view controlplane.PITRView
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &view) != nil || !view.On || view.Segments != 12 || view.Until == nil {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	if rec = serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/db/pitr", `{"on":true,"keep":14}`); rec.Code != http.StatusOK || f.pitr == nil || f.pitr.Keep != 14 {
		t.Fatalf("on: %d %+v", rec.Code, f.pitr)
	}
	if rec = serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/db/pitr", `{"on":false}`); rec.Code != http.StatusOK || !f.pitrSet || f.pitr != nil {
		t.Fatalf("off: %d %+v", rec.Code, f.pitr)
	}
	if rec = serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/db/pitr", `{"on":false,"keep":3}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("keep while off: %d", rec.Code)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/pitr/restore", `{"name":"db-before","time":"2026-12-12T09:41:00Z"}`)
	if rec.Code != http.StatusAccepted || f.pitrRestore == nil || f.pitrRestore.Name != "db-before" ||
		f.pitrRestore.Time == nil || !f.pitrRestore.Time.Equal(time.Date(2026, 12, 12, 9, 41, 0, 0, time.UTC)) {
		t.Fatalf("restore: %d %s %+v", rec.Code, rec.Body, f.pitrRestore)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/pitr/restore", `{}`); rec.Code != http.StatusAccepted || f.pitrRestore.Time != nil {
		t.Fatalf("restore newest: %d %+v", rec.Code, f.pitrRestore)
	}
	if rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db/pitr/restore", `{"time":"yesterday"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad time: %d", rec.Code)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/db-before/switch", "")
	var sw SwitchResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &sw) != nil || len(sw.Switched) != 2 || f.switched != "db-before" {
		t.Fatalf("switch: %d %s", rec.Code, rec.Body)
	}
}
