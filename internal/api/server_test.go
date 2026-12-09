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
)

type fakeControlPlane struct {
	gotTTL  time.Duration
	gotUses int
	removed string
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
