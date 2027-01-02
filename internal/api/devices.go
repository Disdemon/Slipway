package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// The member's devices that get notifications (ADR-115).

// DeviceKey is what a browser subscribes to notifications with.
type DeviceKey struct {
	Key string `json:"key"`
}

func (s *server) deviceKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.cp.PushPublicKey(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, DeviceKey{Key: key})
}

func (s *server) listDevices(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.ListDevices(r.Context(), principalFrom(r.Context()).User.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *server) addDevice(w http.ResponseWriter, r *http.Request) {
	// A token may be limited to some projects or to reading. A device is told
	// of all its member may see.
	if principalFrom(r.Context()).Token != nil {
		writeError(w, http.StatusForbidden, "turn on notifications in the dashboard, on the device that is to get them")
		return
	}
	var req controlplane.DeviceRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	d, err := s.cp.AddDevice(r.Context(), principalFrom(r.Context()).User.ID, req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// DeviceWants is the body of PATCH /api/v1/devices/{id}.
type DeviceWants struct {
	// Wants is any of alerts, approvals and updates.
	Wants []string `json:"wants"`
}

func (s *server) changeDevice(w http.ResponseWriter, r *http.Request) {
	var req DeviceWants
	if !decodeStrict(w, r, &req, 4<<10) {
		return
	}
	s.done(w, s.cp.SetDeviceWants(r.Context(), principalFrom(r.Context()).User.ID, r.PathValue("id"), req.Wants))
}

func (s *server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	s.done(w, s.cp.DeleteDevice(r.Context(), principalFrom(r.Context()).User.ID, r.PathValue("id")))
}

func (s *server) testDevice(w http.ResponseWriter, r *http.Request) {
	s.done(w, s.cp.TestDevice(r.Context(), principalFrom(r.Context()).User.ID, r.PathValue("id")))
}

// done answers a change that has nothing to show.
func (s *server) done(w http.ResponseWriter, err error) {
	if err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
