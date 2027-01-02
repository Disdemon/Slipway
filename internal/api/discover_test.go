package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/discover"
	"github.com/Disdemon/DokForge/internal/state"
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

func (f *fakeControlPlane) LookAtRepository(_ context.Context, src state.GitSource) (controlplane.RepositoryLook, error) {
	if src.Repository == "" {
		return controlplane.RepositoryLook{}, controlplane.ErrInvalidArgument
	}
	return controlplane.RepositoryLook{Repository: src.Repository, Branch: src.Branch, Dockerfile: src.Context + "/" + src.Dockerfile}, nil
}

func (f *fakeControlPlane) LookAtImage(_ context.Context, image string) (controlplane.ImageLook, error) {
	return controlplane.ImageLook{Image: image, Port: 80}, nil
}

func TestDiscover(t *testing.T) {
	f := &fakeControlPlane{}
	for path, want := range map[string]string{
		"/api/v1/discover/repositories?q=umami":                                    `"full_name":"umami"`,
		"/api/v1/discover/images?q=redis":                                          `{"results":[],"unavailable":"busy redis"}`,
		"/api/v1/discover/tags?image=a/b":                                          `"a/b-8"`,
		"/api/v1/discover/image?image=a/b":                                         `{"image":"a/b","port":80}`,
		"/api/v1/discover/repository?repository=r&branch=b&context=c&dockerfile=d": `"repository":"r","branch":"b","dockerfile":"c/d"`,
	} {
		if rec := serve(t, f, http.MethodGet, path, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/discover/repositories", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("no search: %d", rec.Code)
	}
}
