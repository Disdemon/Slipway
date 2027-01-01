package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) PushPublicKey(context.Context) (string, error) { return "key", nil }
func (f *fakeControlPlane) ListDevices(_ context.Context, userID string) ([]state.Device, error) {
	return []state.Device{{ID: "d1", Name: userID, Endpoint: "https://push", Wants: []string{"alerts"}}}, nil
}
func (f *fakeControlPlane) AddDevice(_ context.Context, userID string, req controlplane.DeviceRequest) (state.Device, error) {
	return state.Device{ID: "d2", Name: userID + " " + req.Name}, nil
}
func (f *fakeControlPlane) SetDeviceWants(context.Context, string, string, []string) error {
	return nil
}
func (f *fakeControlPlane) DeleteDevice(context.Context, string, string) error { return nil }
func (f *fakeControlPlane) TestDevice(context.Context, string, string) error   { return nil }

func TestDevicesAreTheMembersOwn(t *testing.T) {
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: teamAuth()})
	if rec := browser(t, h, "GET", "/api/v1/devices", "", "c-viewer", true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"usr_v"`) || strings.Contains(rec.Body.String(), "https://push") {
		t.Errorf("list: %d %s", rec.Code, rec.Body)
	}
	rec := browser(t, h, "POST", "/api/v1/devices", `{"name":"Phone","url":"https://fcm.googleapis.com/abc","keys":{"p256dh":"pub","auth":"sec"},"wants":["alerts"]}`, "c-viewer", true)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "usr_v Phone") {
		t.Errorf("add: %d %s", rec.Code, rec.Body)
	}
	// Who has the address and the keys can send to the phone.
	if e := cp.audits[len(cp.audits)-1]; e.Action != "device.add" || strings.Contains(string(e.Details), "abc") || strings.Contains(string(e.Details), `"sec"`) {
		t.Errorf("audit: %+v %s", e, e.Details)
	}
	// An API token may be limited to a project, and a device is not.
	if rec := serve(t, cp, "POST", "/api/v1/devices", `{"name":"Phone"}`); rec.Code != http.StatusForbidden {
		t.Errorf("with a token: %d %s", rec.Code, rec.Body)
	}
}
