package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) ScanSettings(context.Context) (state.ScanSettings, error) {
	return f.scanSettings, nil
}

func (f *fakeControlPlane) SetScanSettings(_ context.Context, set state.ScanSettings) (state.ScanSettings, error) {
	f.scanSettings = set
	return set, nil
}

func (f *fakeControlPlane) ImageScans(context.Context) ([]state.ServiceScan, error) {
	return []state.ServiceScan{{Project: "shop", Environment: "production", Service: "web"}}, nil
}

func (f *fakeControlPlane) ImageScan(_ context.Context, _, _, _ string, deploy int) (controlplane.ImageScanView, error) {
	return controlplane.ImageScanView{Scan: &state.ImageScan{ScanSummary: state.ScanSummary{Deploy: deploy}, Holes: []state.Hole{}}}, nil
}

func (f *fakeControlPlane) StartImageScan(context.Context, string, string, string) (controlplane.ImageScanView, error) {
	return controlplane.ImageScanView{Scanning: true}, nil
}

func (f *fakeControlPlane) AcceptHoles(_ context.Context, _, _, _ string, req controlplane.AcceptHoles) (controlplane.ImageScanView, error) {
	f.accepted = req
	return controlplane.ImageScanView{}, nil
}

func TestImageScans(t *testing.T) {
	const service = "/api/v1/projects/shop/services/web/scan"
	cp := &fakeControlPlane{}
	if rec := serve(t, cp, http.MethodPut, "/api/v1/image-scans", `{"enabled":true,"stop_at":"critical"}`); rec.Code != http.StatusOK || !cp.scanSettings.Enabled {
		t.Fatalf("settings: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/image-scans", ""); !strings.Contains(rec.Body.String(), `"stop_at":"critical"`) || !strings.Contains(rec.Body.String(), `"service":"web"`) {
		t.Errorf("list: %s", rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, service+"?deploy=4", ""); !strings.Contains(rec.Body.String(), `"deploy":4`) {
		t.Errorf("scan of a deploy: %s", rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, service+"?deploy=x", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("deploy x: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodPost, service, ""); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"scanning":true`) {
		t.Errorf("scan now: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPost, service+"/accept", `{"holes":["CVE-1"],"accept":true,"deploy":4}`); rec.Code != http.StatusOK ||
		!slices.Equal(cp.accepted.Holes, []string{"CVE-1"}) || cp.accepted.Deploy != 4 {
		t.Errorf("accept: %d %+v", rec.Code, cp.accepted)
	}
}
