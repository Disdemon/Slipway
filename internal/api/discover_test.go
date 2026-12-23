package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/discover"
)

func (f *fakeControlPlane) FindRepositories(_ context.Context, q string) (controlplane.Found[discover.Repository], error) {
	if q == "" {
		return controlplane.Found[discover.Repository]{}, controlplane.ErrInvalidArgument
	}
	return controlplane.Found[discover.Repository]{Results: []discover.Repository{{FullName: q}}}, nil
}

func (f *fakeControlPlane) FindImages(_ context.Context, q string) (controlplane.Found[discover.Image], error) {
	return controlplane.Found[discover.Image]{Results: []discover.Image{}, Unavailable: "busy " + q}, nil
}

func (f *fakeControlPlane) ImageTags(_ context.Context, image string) (controlplane.Found[string], error) {
	return controlplane.Found[string]{Results: []string{image + "-8"}}, nil
}

func TestDiscover(t *testing.T) {
	f := &fakeControlPlane{}
	for path, want := range map[string]string{
		"/api/v1/discover/repositories?q=umami": `"full_name":"umami"`,
		"/api/v1/discover/images?q=redis":       `{"results":[],"unavailable":"busy redis"}`,
		"/api/v1/discover/tags?image=a/b":       `"a/b-8"`,
	} {
		if rec := serve(t, f, http.MethodGet, path, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/discover/repositories", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("no search: %d", rec.Code)
	}
}
