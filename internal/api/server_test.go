package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/version"
	"github.com/Disdemon/Slipway/internal/workload"
)

type fakeControlPlane struct {
	gotTTL  time.Duration
	gotUses int
	removed string
	setSpec workload.Spec
}

func (f *fakeControlPlane) SetWorkload(_ context.Context, nodeID string, spec workload.Spec) (uint64, error) {
	if nodeID != "node-1" {
		return 0, controlplane.ErrNodeNotFound
	}
	if err := spec.Validate(); err != nil {
		return 0, controlplane.ErrInvalidArgument
	}
	f.setSpec = spec
	return 7, nil
}

func (f *fakeControlPlane) RemoveWorkload(_ context.Context, nodeID, name string) (uint64, error) {
	if nodeID != "node-1" || name != "web" {
		return 0, controlplane.ErrNodeNotFound
	}
	return 8, nil
}

func (f *fakeControlPlane) NodeWorkloads(_ context.Context, nodeID string) (controlplane.NodeWorkloads, error) {
	return controlplane.NodeWorkloads{NodeID: nodeID, Workloads: []controlplane.WorkloadView{
		{Spec: workload.Spec{Name: "web", Image: "nginx"}, Status: &controlplane.WorkloadStatus{State: "running", Current: true}},
	}}, nil
}

func (f *fakeControlPlane) CreateJoinToken(_ context.Context, ttl time.Duration, uses int) (controlplane.IssuedToken, error) {
	f.gotTTL, f.gotUses = ttl, uses
	if uses > controlplane.MaxTokenUses {
		return controlplane.IssuedToken{}, controlplane.ErrInvalidArgument
	}
	return controlplane.IssuedToken{Token: "sj1.x", Uses: uses, JoinCommand: "slip-agent join"}, nil
}

func (f *fakeControlPlane) ListNodes(context.Context) ([]controlplane.NodeStatus, error) {
	return []controlplane.NodeStatus{{Node: state.Node{ID: "node-1", Hostname: "web-1"}, Connected: true}}, nil
}

func (f *fakeControlPlane) RemoveNode(_ context.Context, id string) error {
	if id != "node-1" {
		return controlplane.ErrNodeNotFound
	}
	f.removed = id
	return nil
}

func serve(t *testing.T, cp ControlPlane, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	rec := httptest.NewRecorder()
	NewHandler(cp, slog.New(slog.DiscardHandler)).ServeHTTP(rec, httptest.NewRequest(method, path, r))
	return rec
}

func TestHealth(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/healthz", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Fatalf("got %d %q, want 200 ok", rec.Code, rec.Body.String())
	}
}

func TestVersion(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/api/v1/version", "")
	var got version.Info
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got != version.Get() {
		t.Fatalf("version = %+v, want %+v", got, version.Get())
	}
}

func TestUnknownMethodRejected(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodPost, "/healthz", "")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestCreateJoinToken(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPost, "/api/v1/join-tokens", `{"ttl":"30m","uses":3}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: %s", rec.Code, rec.Body)
	}
	if cp.gotTTL != 30*time.Minute || cp.gotUses != 3 {
		t.Fatalf("control plane got ttl=%s uses=%d", cp.gotTTL, cp.gotUses)
	}
}

func TestCreateJoinTokenDefaultsWithEmptyBody(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPost, "/api/v1/join-tokens", "")
	if rec.Code != http.StatusCreated || cp.gotTTL != 0 || cp.gotUses != 0 {
		t.Fatalf("status = %d, ttl=%s uses=%d; want 201 with zero values", rec.Code, cp.gotTTL, cp.gotUses)
	}
}

func TestCreateJoinTokenBadInput(t *testing.T) {
	for name, body := range map[string]string{
		"not json":     `ttl=1h`,
		"bad duration": `{"ttl":"soon"}`,
		"rejected":     `{"uses":1000}`,
	} {
		t.Run(name, func(t *testing.T) {
			if rec := serve(t, &fakeControlPlane{}, http.MethodPost, "/api/v1/join-tokens", body); rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
}

func TestListNodes(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/api/v1/nodes", "")
	var got struct {
		Nodes []controlplane.NodeStatus `json:"nodes"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Nodes) != 1 || got.Nodes[0].ID != "node-1" || !got.Nodes[0].Connected {
		t.Fatalf("nodes = %+v", got.Nodes)
	}
}

func TestRemoveNode(t *testing.T) {
	cp := &fakeControlPlane{}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/nodes/node-1", ""); rec.Code != http.StatusNoContent || cp.removed != "node-1" {
		t.Fatalf("status = %d removed = %q", rec.Code, cp.removed)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/nodes/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown node: status = %d, want 404", rec.Code)
	}
}

func TestPutWorkload(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPut, "/api/v1/nodes/node-1/workloads/web", `{"image":"nginx:1.27","ports":[{"host_port":8080,"container_port":80}]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"generation":7`) {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if cp.setSpec.Name != "web" || cp.setSpec.Image != "nginx:1.27" || cp.setSpec.Ports[0].HostPort != 8080 {
		t.Fatalf("spec = %+v", cp.setSpec)
	}
}

func TestPutWorkloadRejects(t *testing.T) {
	for name, c := range map[string]struct {
		path, body string
		want       int
	}{
		"unknown field":   {"/api/v1/nodes/node-1/workloads/web", `{"image":"nginx","privileged":true}`, http.StatusBadRequest},
		"name mismatch":   {"/api/v1/nodes/node-1/workloads/web", `{"name":"api","image":"nginx"}`, http.StatusBadRequest},
		"invalid spec":    {"/api/v1/nodes/node-1/workloads/web", `{"image":""}`, http.StatusBadRequest},
		"unknown node":    {"/api/v1/nodes/node-9/workloads/web", `{"image":"nginx"}`, http.StatusNotFound},
		"not json at all": {"/api/v1/nodes/node-1/workloads/web", `image=nginx`, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			if rec := serve(t, &fakeControlPlane{}, http.MethodPut, c.path, c.body); rec.Code != c.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, c.want, rec.Body)
			}
		})
	}
}

func TestDeleteAndListWorkloads(t *testing.T) {
	if rec := serve(t, &fakeControlPlane{}, http.MethodDelete, "/api/v1/nodes/node-1/workloads/web", ""); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := serve(t, &fakeControlPlane{}, http.MethodDelete, "/api/v1/nodes/node-1/workloads/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing: %d", rec.Code)
	}
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/api/v1/nodes/node-1/workloads", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"running"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
}
