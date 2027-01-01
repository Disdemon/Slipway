package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFind(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/repositories":
			fmt.Fprint(w, `{"items":[{"full_name":"a/b","clone_url":"https://github.com/a/b.git"}]}`)
		case "/v2/repositories/library/redis/tags":
			fmt.Fprint(w, `{"results":[{"name":"8"}]}`)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	cp := newControlPlane(t, nil)
	cp.discover.GitHubAPI, cp.discover.HubAPI = srv.URL, srv.URL
	ctx := context.Background()
	if got, err := cp.FindRepositories(ctx, "b"); err != nil || len(got.Results) != 1 || got.Unavailable != "" {
		t.Errorf("%+v %v", got, err)
	}
	if got, err := cp.ImageTags(ctx, "redis"); err != nil || len(got.Results) != 1 {
		t.Errorf("%+v %v", got, err)
	}
	// Docker Hub being down is said, and is not DokForge's failure.
	if got, err := cp.FindImages(ctx, "b"); err != nil || got.Results == nil || !strings.Contains(got.Unavailable, "Docker Hub") {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := cp.FindImages(ctx, " "); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("nothing to search for: %v", err)
	}
}
