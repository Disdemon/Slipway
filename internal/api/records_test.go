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

func (f *fakeControlPlane) DeployRecords(_ context.Context, _ state.User, project string, q state.RecordFilter) ([]state.DeployRecord, error) {
	of := state.RecordOf{Project: project, Environment: q.Environment, Service: q.Query}
	return []state.DeployRecord{{RecordOf: of, CreatedAt: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), Actor: "alice@example.com"}}, nil
}

func (f *fakeControlPlane) BackupRecords(_ context.Context, _ state.User, _ string, q state.RecordFilter) ([]state.BackupRecord, error) {
	return []state.BackupRecord{{Backup: state.Backup{Kind: q.Kind, Status: state.BackupStatus(q.Status)}}}, nil
}

func (f *fakeControlPlane) NewestBackups(context.Context, state.User) ([]state.BackupRecord, error) {
	return nil, nil
}

func (f *fakeControlPlane) RequestsNow(context.Context, state.User) ([]controlplane.RequestsNow, error) {
	return []controlplane.RequestsNow{}, nil
}

func TestRecords(t *testing.T) {
	h := NewHandler(&fakeControlPlane{}, Options{Auth: teamAuth()})
	for cookie, actor := range map[string]string{"c-admin": "alice@example.com", "c-viewer": ""} {
		var page DeployPage
		rec := browser(t, h, "GET", "/api/v1/deploys?project=shop&environment=other&q=web&limit=1", "", cookie, true)
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil || len(page.Deploys) != 1 || page.Next == nil ||
			page.Deploys[0].Actor != actor || page.Deploys[0].RecordOf != (state.RecordOf{Project: "shop", Environment: "other", Service: "web"}) {
			t.Errorf("%s: %d %s", cookie, rec.Code, rec.Body)
		}
	}
	var page BackupPage
	rec := browser(t, h, "GET", "/api/v1/backups?kind=drill&status=failed", "", "c-viewer", true)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil || page.Backups[0].Kind != state.KindDrill ||
		page.Backups[0].Status != state.BackupFailed || page.Next != nil {
		t.Errorf("backups: %d %s", rec.Code, rec.Body)
	}
	for path, want := range map[string]string{"/api/v1/backups/newest": `{"backups":[]}`, "/api/v1/requests": `{"services":[]}`} {
		if rec := browser(t, h, "GET", path, "", "c-viewer", true); rec.Code != http.StatusOK || rec.Body.String() != want+"\n" {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	for _, bad := range []string{"limit=0", "limit=201", "before=yesterday"} {
		if rec := browser(t, h, "GET", "/api/v1/deploys?"+bad, "", "c-viewer", true); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}
