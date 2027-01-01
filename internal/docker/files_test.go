package docker

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestCreateContainerWritesFiles(t *testing.T) {
	var got []string
	removed := false
	fail := false
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if noImage(w, r) {
			return
		}
		at := r.URL.Query().Get("path")
		switch {
		case r.URL.Path == "/v1.44/containers/create":
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "hunter2") {
				t.Errorf("the content is in the container's settings: %s", body)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"c1"}`)
		case r.Method == http.MethodHead && r.URL.Path == "/v1.44/containers/c1/archive":
			if at != "/etc" {
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodPut && r.URL.Path == "/v1.44/containers/c1/archive":
			if fail {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"message":"volume is read-only"}`)
				return
			}
			tr := tar.NewReader(r.Body)
			for {
				h, err := tr.Next()
				if errors.Is(err, io.EOF) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				content, _ := io.ReadAll(tr)
				got = append(got, at+" "+h.Name+" "+string(content))
			}
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.44/containers/c1":
			removed = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	cfg := ContainerConfig{Image: "app", Files: []File{{Path: "/etc/app/conf.d/a.conf", Content: "hunter2"}, {Path: "/top", Content: ""}}}
	if id, err := c.CreateContainer(context.Background(), "web", cfg); err != nil || id != "c1" {
		t.Fatalf("%q, %v", id, err)
	}
	if want := []string{"/etc app/ ", "/etc app/conf.d/ ", "/etc app/conf.d/a.conf hunter2", "/ top "}; !slices.Equal(got, want) {
		t.Errorf("wrote %q, want %q", got, want)
	}

	// A container that lacks its files must not be started, or left behind.
	fail = true
	if id, err := c.CreateContainer(context.Background(), "web", cfg); err == nil || id != "" || !removed || !strings.Contains(err.Error(), "/etc/app/conf.d/a.conf") {
		t.Errorf("%q, %v, removed %v", id, err, removed)
	}
}
