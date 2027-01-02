package reconcile

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/sites"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestSiteAgainstRealDocker has a real Caddy serve a website from images of
// files only, which can run nothing: a first version, a second one without a
// reload, and a container in between. It runs when DOKFORGE_DOCKER_TESTS=1.
func TestSiteAgainstRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("docker: %v", err)
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	nodeID, network, app := "test-"+suffix, "dokforge-test-"+suffix, "site-"+suffix
	dir := t.TempDir() // before the cleanup below, so it is removed after it
	var images []string
	t.Cleanup(func() {
		bg := context.Background()
		for _, labels := range []map[string]string{{LabelNode: nodeID}, {LabelProxy: nodeID}} {
			cs, err := client.ListContainers(bg, labels)
			if err != nil {
				t.Errorf("cleanup: %v", err)
				continue
			}
			for _, c := range cs {
				_ = client.RemoveContainer(bg, c.ID)
			}
		}
		for _, image := range images {
			_ = client.RemoveImage(bg, image)
		}
		if err := client.RemoveNetwork(bg, network); err != nil {
			t.Errorf("cleanup network: %v", err)
		}
	})
	imageOf := func(version string) string {
		t.Helper()
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for name, text := range map[string]string{
			"app/dist/index.html":                "home " + version,
			"app/dist/about.html":                "about " + version,
			"app/dist/assets/app-Bw3xQ9zK.js":    "script of both",
			"app/dist/assets/" + version + ".js": "script of " + version,
			"app/server.js":                      "not for visitors",
		} {
			_ = tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(text))})
			_, _ = tw.Write([]byte(text))
		}
		_ = tw.Close()
		image := "dokforge-test-" + app + ":" + version
		cmd := exec.CommandContext(ctx, "docker", "import", "-c", "WORKDIR /app", "-", image)
		cmd.Stdin = &buf
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("docker import: %v: %s", err, out)
		}
		images = append(images, image)
		return image
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	httpsPort := freePort(t)
	site := func(version string) workload.Spec {
		return workload.Spec{Name: app, Image: imageOf(version), Site: &workload.Site{Folder: "dist", Assets: "assets", Fallback: workload.SiteIndex}}
	}
	domain := app + ".localhost"
	desired := Desired{Known: true, Generation: 1, Workloads: []workload.Spec{site("one")},
		Routes: []*agentv1.Route{{Domain: domain, Workload: app, Port: 8080}}}
	w := &Workloads{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired }, Network: network, Log: log,
		StopTimeout: time.Second, PullTimeout: 2 * time.Minute, Sites: &sites.Store{Dir: filepath.Join(dir, SitesDir)},
	}
	var status *agentv1.ProxyStatus
	p := &Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Dir: dir, Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: freePort(t), HTTPSPort: httpsPort, Serving: w.Serving, Site: w.Site,
		OnStatus: func(st *agentv1.ProxyStatus) { status = st }, Log: log, PullTimeout: 2 * time.Minute,
	}
	pass := func(spec workload.Spec) {
		t.Helper()
		desired.Workloads = []workload.Spec{spec}
		if err := errors.Join(w.Reconcile(ctx), p.Reconcile(ctx)); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
			t.Fatalf("proxy status = %v", status)
		}
	}
	containers := func() int {
		t.Helper()
		cs, err := client.ListContainers(ctx, map[string]string{LabelNode: nodeID, LabelWorkload: app})
		if err != nil {
			t.Fatal(err)
		}
		return len(cs)
	}
	c := edgeClient(httpsPort, domain)
	// expect asks until the answer is right: the first certificate takes a moment.
	expect := func(path, want string) *http.Response {
		t.Helper()
		var last string
		for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(300 * time.Millisecond) {
			resp, err := c.Get("https://" + domain + path)
			if err != nil {
				last = err.Error()
				continue
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if last = resp.Status + " " + string(body); resp.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == want {
				return resp
			}
		}
		t.Fatalf("%s: %s, want %q", path, last, want)
		return nil
	}

	pass(desired.Workloads[0])
	expect("/", "home one")
	expect("/about", "about one")
	expect("/a/page/of/the/app", "home one")
	if got := expect("/assets/app-Bw3xQ9zK.js", "script of both").Header.Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("a file whose name changes with it: Cache-Control %q", got)
	}
	if n := containers(); n != 0 {
		t.Errorf("%d containers are left of a website that needs none", n)
	}

	// The proxy finds the new version by itself, and still has what a page of
	// the old one loads.
	desired.Workloads = []workload.Spec{site("two")}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	expect("/", "home two")
	expect("/assets/one.js", "script of one")
	if err := p.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}

	// Into a container and out again.
	pass(workload.Spec{Name: app, Image: "busybox:1.37",
		Command: []string{"sh", "-c", "mkdir /www && echo from a container > /www/index.html && exec httpd -f -p 8080 -h /www"}})
	expect("/", "from a container")
	pass(site("three"))
	expect("/", "home three")
	if n := containers(); n != 0 {
		t.Errorf("%d containers are left after going back to files", n)
	}
}
