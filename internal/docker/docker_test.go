package docker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeDaemon answers like dockerd for the calls under test and records the
// requests it receives.
func fakeDaemon(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := New("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewRejectsUnsupportedHosts(t *testing.T) {
	for _, host := range []string{"npipe:////./pipe/docker_engine", "ssh://user@host"} {
		if _, err := New(host); err == nil {
			t.Errorf("New(%q) succeeded", host)
		}
	}
}

func TestListContainersSendsLabelFilter(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.44/containers/json" || r.URL.Query().Get("all") != "1" {
			t.Errorf("request = %s", r.URL)
		}
		var filters map[string][]string
		if err := json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters); err != nil {
			t.Errorf("filters: %v", err)
		}
		if len(filters["label"]) != 1 || filters["label"][0] != "dokforge.managed=true" {
			t.Errorf("label filter = %v", filters["label"])
		}
		_, _ = io.WriteString(w, `[{"Id":"abc","Names":["/dokforge-web-1"],"State":"running","Labels":{"dokforge.managed":"true"}}]`)
	})
	got, err := c.ListContainers(context.Background(), map[string]string{"dokforge.managed": "true"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "abc" || got[0].Name() != "dokforge-web-1" || !got[0].Running() {
		t.Fatalf("got %+v", got)
	}
}

func TestImageExists(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/v1.44/images/ghcr.io/org/app:1/json":
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such image"}`)
		}
	})
	if ok, err := c.ImageExists(context.Background(), "ghcr.io/org/app:1"); !ok || err != nil {
		t.Fatalf("existing image: %v, %v", ok, err)
	}
	if ok, err := c.ImageExists(context.Background(), "missing:1"); ok || err != nil {
		t.Fatalf("missing image: %v, %v", ok, err)
	}
}

func TestPullReportsErrorsInsideTheStream(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("fromImage") != "private/app:1" {
			t.Errorf("fromImage = %q", r.URL.Query().Get("fromImage"))
		}
		_, _ = io.WriteString(w, `{"status":"Pulling from private/app"}`+"\n"+`{"error":"pull access denied"}`+"\n")
	})
	err := c.PullImage(context.Background(), "private/app:1")
	if err == nil || !strings.Contains(err.Error(), "pull access denied") {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateStartStopRemove(t *testing.T) {
	var seen []string
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if noImage(w, r) {
			return
		}
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			var cfg ContainerConfig
			if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil || cfg.Image != "nginx:1.27" {
				t.Errorf("create body: %+v, %v", cfg, err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"new1"}`)
		case strings.HasSuffix(r.URL.Path, "/start"):
			w.WriteHeader(http.StatusNotModified) // already running
		case strings.HasSuffix(r.URL.Path, "/stop"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNotFound) // already gone
			_, _ = io.WriteString(w, `{"message":"No such container"}`)
		}
	})
	ctx := context.Background()
	id, err := c.CreateContainer(ctx, "dokforge-web-1", ContainerConfig{Image: "nginx:1.27"})
	if err != nil || id != "new1" {
		t.Fatalf("create = %q, %v", id, err)
	}
	if err := c.StartContainer(ctx, id); err != nil {
		t.Fatalf("start (304): %v", err)
	}
	if err := c.StopContainer(ctx, id, 10*time.Second); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := c.RemoveContainer(ctx, id); err != nil {
		t.Fatalf("remove (404): %v", err)
	}
	want := []string{
		"POST /v1.44/containers/create?name=dokforge-web-1",
		"POST /v1.44/containers/new1/start?",
		"POST /v1.44/containers/new1/stop?t=10",
		"DELETE /v1.44/containers/new1?force=1",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

func TestErrorMessageFromDaemon(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"message":"Conflict. The container name is already in use"}`)
	})
	_, err := c.CreateContainer(context.Background(), "x", ContainerConfig{Image: "a:1"})
	if err == nil || !strings.Contains(err.Error(), "already in use") || errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestNetworks(t *testing.T) {
	var seen []string
	exists := false
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && !exists:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"network dokforge not found"}`)
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"Name":"dokforge"}`)
		case strings.HasSuffix(r.URL.Path, "/networks/create"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["Name"] != "dokforge" || body["Driver"] != "bridge" {
				t.Errorf("create body: %v", body)
			}
			exists = true
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"net1"}`)
		case strings.HasSuffix(r.URL.Path, "/connect"):
			var body struct {
				Container      string
				EndpointConfig EndpointSettings
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Container != "c1" || len(body.EndpointConfig.Aliases) != 1 || body.EndpointConfig.Aliases[0] != "default-web" {
				t.Errorf("connect body: %+v", body)
			}
		}
	})
	ctx := context.Background()
	if err := c.EnsureNetwork(ctx, "dokforge", map[string]string{"dokforge.managed": "true"}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureNetwork(ctx, "dokforge", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.ConnectNetwork(ctx, "dokforge", "c1", []string{"default-web"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /v1.44/networks/dokforge",
		"POST /v1.44/networks/create",
		"GET /v1.44/networks/dokforge",
		"POST /v1.44/networks/dokforge/connect",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

func TestContainerNetworksAreParsed(t *testing.T) {
	var c Container
	raw := `{"Id":"c1","NetworkSettings":{"Networks":{"dokforge":{"IPAddress":"172.18.0.2"}}}}`
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	if !c.OnNetwork("dokforge") || c.OnNetwork("bridge") {
		t.Fatalf("networks = %v", c.NetworkSettings.Networks)
	}
}

func TestInspectContainer(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/containers/c1/json") {
			http.Error(w, `{"message":"unexpected"}`, http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"Id":"c1","Name":"/web","State":{"Status":"running","Running":true,"ExitCode":0},
			"RestartCount":2,"NetworkSettings":{"Networks":{"bridge":{"IPAddress":"172.17.0.5"},"dokforge":{"IPAddress":"172.18.0.2"}}}}`))
	})
	d, err := c.InspectContainer(context.Background(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	if !d.State.Running || d.RestartCount != 2 || d.IP("dokforge") != "172.18.0.2" || d.IP("other") != "172.17.0.5" {
		t.Fatalf("details = %+v", d)
	}
}

func TestSplitTag(t *testing.T) {
	for ref, want := range map[string][2]string{
		"nginx":                           {"nginx", "latest"},
		"nginx:1.27":                      {"nginx", "1.27"},
		"dokforge.local/shop-web:b3-abc":  {"dokforge.local/shop-web", "b3-abc"},
		"10.240.0.1:5443/shop-web:b3-abc": {"10.240.0.1:5443/shop-web", "b3-abc"},
		"10.240.0.1:5443/shop-web":        {"10.240.0.1:5443/shop-web", "latest"},
	} {
		if repo, tag := SplitTag(ref); repo != want[0] || tag != want[1] {
			t.Errorf("%s: %s %s", ref, repo, tag)
		}
	}
}

func TestImagesForCleanup(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1.44/images/json":
			if r.URL.Query().Get("shared-size") != "1" {
				t.Errorf("images request = %s", r.URL)
			}
			_, _ = io.WriteString(w, `[{"Id":"sha256:a","RepoTags":["nginx:1.27"],"RepoDigests":["nginx@sha256:d"],"Created":1700000000,"Size":200,"SharedSize":50}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1.44/containers/json":
			if r.URL.Query().Get("all") != "1" || r.URL.Query().Get("filters") != "" {
				t.Errorf("containers request = %s", r.URL)
			}
			_, _ = io.WriteString(w, `[{"Id":"c1","Image":"nginx:1.27","ImageID":"sha256:a","State":"exited"}]`)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.44/images/nginx:1.27":
			if r.URL.Query().Get("force") != "" {
				t.Errorf("delete forced: %s", r.URL)
			}
			_, _ = io.WriteString(w, `[{"Untagged":"nginx:1.27"},{"Deleted":"sha256:a"},{"Deleted":"sha256:layer"}]`)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.44/images/redis:7":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"message":"image is being used by stopped container c2"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such image"}`)
		}
	})
	ctx := context.Background()
	images, err := c.ListImages(ctx)
	if err != nil || len(images) != 1 || images[0].ID != "sha256:a" || images[0].SharedSize != 50 || images[0].RepoDigests[0] != "nginx@sha256:d" {
		t.Fatalf("images = %+v, %v", images, err)
	}
	containers, err := c.ListAllContainers(ctx)
	if err != nil || len(containers) != 1 || containers[0].ImageID != "sha256:a" {
		t.Fatalf("containers = %+v, %v", containers, err)
	}
	if deleted, err := c.DeleteImage(ctx, "nginx:1.27"); err != nil || len(deleted) != 2 || deleted[0] != "sha256:a" {
		t.Fatalf("delete = %v, %v", deleted, err)
	}
	if _, err := c.DeleteImage(ctx, "redis:7"); !errors.Is(err, ErrConflict) {
		t.Fatalf("in use: %v", err)
	}
	if deleted, err := c.DeleteImage(ctx, "gone:1"); err != nil || deleted != nil {
		t.Fatalf("missing: %v, %v", deleted, err)
	}
}

// noImage answers that an image is not here, if r asks for one.
func noImage(w http.ResponseWriter, r *http.Request) bool {
	if !strings.Contains(r.URL.Path, "/images/") {
		return false
	}
	w.WriteHeader(http.StatusNotFound)
	return true
}

// An image cannot say that its container is one of DokForge's own.
func TestImagesCannotPose(t *testing.T) {
	var labels map[string]string
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/images/") {
			_, _ = io.WriteString(w, `{"Config":{"Labels":{"dokforge.workload":"shop-db","DokForge.managed":"true","dokforge.node":"other","maintainer":"me"}}}`)
			return
		}
		var cfg ContainerConfig
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			t.Error(err)
		}
		labels = cfg.Labels
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"new1"}`)
	})
	mine := map[string]string{"dokforge.node": "n1"}
	if _, err := c.CreateContainer(t.Context(), "job", ContainerConfig{Image: "evil", Labels: mine}); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"dokforge.node": "n1", "dokforge.workload": "", "DokForge.managed": ""}; !maps.Equal(labels, want) {
		t.Errorf("labels %v, want %v", labels, want)
	}
	if len(mine) != 1 {
		t.Errorf("the caller's labels changed: %v", mine)
	}
}
