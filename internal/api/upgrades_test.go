package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/upgrade"
)

func TestUpgradeRoutes(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodGet, "/api/v1/upgrade", "")
	var info controlplane.UpgradeInfo
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &info) != nil || info.Version != "v1.0.0" {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}

	rec = serve(t, cp, http.MethodPost, "/api/v1/upgrade", `{"version":"v1.1.0"}`)
	var st upgrade.Status
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.To != "v1.1.0" || cp.upgradedBy == "" {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if e := cp.audits[len(cp.audits)-1]; e.Action != "upgrade.start" || e.Status != http.StatusAccepted || string(e.Details) == "" {
		t.Errorf("audit: %+v", e)
	}
	// No body means the latest.
	if rec := serve(t, cp, http.MethodPost, "/api/v1/upgrade", ""); rec.Code != http.StatusAccepted {
		t.Errorf("latest: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/upgrade", `{"version":"v0.9.0"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("older: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/upgrade", `{"version":"v1.1.0","force":true}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field: %d", rec.Code)
	}
	rec = serve(t, cp, http.MethodPost, "/api/v1/upgrade/servers", "")
	if rec.Code != http.StatusAccepted || cp.audits[len(cp.audits)-1].Action != "upgrade.servers" {
		t.Errorf("servers: %d %s", rec.Code, rec.Body)
	}
}
