package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestControlPlaneBackupRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/control-plane-backup/run", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("run while off: %d %s", rec.Code, rec.Body)
	}
	rec := serve(t, cp, http.MethodPost, "/api/v1/control-plane-backup/key", "")
	var key RecoveryKeyResponse
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &key) != nil || key.RecoveryKey != "SWRK1-TEST" {
		t.Fatalf("key: %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("the key's answer may be cached")
	}
	e := cp.audits[len(cp.audits)-1]
	if e.Action != "control_plane_backup.key" || strings.Contains(string(e.Details), "SWRK1") {
		t.Errorf("audit: %+v", e)
	}
	rec = serve(t, cp, http.MethodGet, "/api/v1/control-plane-backup", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Errorf("get: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/control-plane-backup/run", ""); rec.Code != http.StatusAccepted ||
		cp.audits[len(cp.audits)-1].Action != "control_plane_backup.run" {
		t.Errorf("run: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/control-plane-backup/key", ""); rec.Code != http.StatusNoContent ||
		cp.audits[len(cp.audits)-1].Action != "control_plane_backup.off" || cp.cpBackupOn {
		t.Errorf("off: %d %s", rec.Code, rec.Body)
	}
}
