package build

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestBuildKitAgainstRealDocker builds testdata/site from this repository,
// at the commit under test, with a real BuildKit daemon, and checks that the
// image lands in Docker. It runs when DOKFORGE_DOCKER_TESTS=1 and CI names the
// repository and commit in DOKFORGE_BUILD_TEST_REPO and DOKFORGE_BUILD_TEST_COMMIT.
func TestBuildKitAgainstRealDocker(t *testing.T) {
	repo, commit := os.Getenv("DOKFORGE_BUILD_TEST_REPO"), os.Getenv("DOKFORGE_BUILD_TEST_COMMIT")
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" || repo == "" || commit == "" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1, DOKFORGE_BUILD_TEST_REPO and DOKFORGE_BUILD_TEST_COMMIT to build with real BuildKit")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("docker: %v", err)
	}

	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	nodeID := "test-" + suffix
	name := "dokforge-buildkit-test-" + suffix
	app := "default-site-" + suffix
	image := workload.BuiltImage(app, 1, commit)
	t.Cleanup(func() {
		bg := context.Background()
		cs, err := client.ListContainers(bg, map[string]string{LabelBuildKit: nodeID})
		if err != nil {
			t.Errorf("cleanup: %v", err)
		}
		for _, c := range cs {
			_ = client.RemoveContainer(bg, c.ID)
		}
		if err := client.RemoveImage(bg, image); err != nil {
			t.Errorf("cleanup image: %v", err)
		}
		if err := client.RemoveVolume(bg, name); err != nil {
			t.Errorf("cleanup volume: %v", err)
		}
	})

	var mu sync.Mutex
	desired := &agentv1.DesiredState{
		Builder: &agentv1.BuilderSettings{CpuMillis: 1000, MemoryBytes: 1 << 30},
		Builds: []*agentv1.Build{{
			Workload: app, Number: 1, Repository: repo, Commit: commit,
			Dockerfile: "Dockerfile", Context: "internal/build/testdata/site", Image: image,
		}},
	}
	never := make(chan struct{})
	r := &Runner{
		Docker: client, NodeID: nodeID, Name: name, Volume: name,
		ConfigDir: t.TempDir(), hubMirror: "mirror.gcr.io",
		Current: func() *agentv1.DesiredState { mu.Lock(); defer mu.Unlock(); return desired },
		Changed: func() <-chan struct{} { return never },
		Log:     slog.New(slog.NewTextHandler(os.Stderr, nil)),
		// Pulling BuildKit and busybox can take a while on a cold runner.
		ReadyTimeout: 2 * time.Minute, PullTimeout: 5 * time.Minute,
	}
	status := func(number uint64) *agentv1.BuildStatus {
		t.Helper()
		for _, s := range r.Statuses() {
			if s.GetNumber() == number {
				return s
			}
		}
		t.Fatalf("no status for build #%d", number)
		return nil
	}

	if !r.Pass(ctx) {
		t.Fatal("the runner did not take the build")
	}
	s := status(1)
	if s.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
		t.Fatalf("build #1 is %s: %s\n%s", s.GetState(), s.GetMessage(), s.GetLogTail())
	}
	if ok, err := client.ImageExists(ctx, image); err != nil || !ok {
		t.Fatalf("image %s after the build: %v %v", image, ok, err)
	}
	if !strings.Contains(s.GetLogTail(), "Built "+image) {
		t.Errorf("log lacks the outcome:\n%s", s.GetLogTail())
	}

	// A Dockerfile that is not there fails the build with BuildKit's reason.
	mu.Lock()
	desired = &agentv1.DesiredState{Builder: desired.Builder, Builds: []*agentv1.Build{{
		Workload: app, Number: 2, Repository: repo, Commit: commit,
		Dockerfile: "Missing.Dockerfile", Context: "internal/build/testdata/site", Image: workload.BuiltImage(app, 2, commit),
	}}}
	mu.Unlock()
	if !r.Pass(ctx) {
		t.Fatal("the runner did not take build #2")
	}
	if s := status(2); s.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || s.GetMessage() == "" {
		t.Fatalf("build #2 is %s: %q\n%s", s.GetState(), s.GetMessage(), s.GetLogTail())
	}

	// A directory without a Dockerfile builds with Railpack.
	zero := workload.BuiltImage(app, 3, commit)
	t.Cleanup(func() { _ = client.RemoveImage(context.Background(), zero) })
	mu.Lock()
	desired = &agentv1.DesiredState{Builder: desired.Builder, Builds: []*agentv1.Build{{
		Workload: app, Number: 3, Repository: repo, Commit: commit,
		Dockerfile: "Dockerfile", Context: "internal/build/testdata/zero", Image: zero,
	}}}
	mu.Unlock()
	if !r.Pass(ctx) {
		t.Fatal("the runner did not take build #3")
	}
	if s := status(3); s.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || !strings.Contains(s.GetLogTail(), "building with Railpack") {
		t.Fatalf("build #3 is %s: %q\n%s", s.GetState(), s.GetMessage(), s.GetLogTail())
	}
	if ok, err := client.ImageExists(ctx, zero); err != nil || !ok {
		t.Fatalf("image %s after the Railpack build: %v %v", zero, ok, err)
	}
	// What the reconciler knows Railpack's images by, to hand them a command.
	entrypoint, err := client.ImageEntrypoint(ctx, zero)
	if err != nil || !slices.Equal(entrypoint, []string{"/bin/bash", "-c"}) {
		t.Errorf("the Railpack image's entrypoint is %q, %v", entrypoint, err)
	}
	env, err := client.ImageEnv(ctx, zero)
	if err != nil || !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "RAILPACK_BUILT_AT=") }) {
		t.Errorf("the Railpack image does not say that Railpack built it: %q, %v", env, err)
	}
	if found := status(3).GetSite(); found != nil {
		t.Errorf("an app with a server is taken for a website: %v", found)
	}

	// Of an app that is only files, the build says where they are, and the
	// image has them there.
	for number, c := range map[uint64]struct {
		context, page string
		want          *agentv1.FoundSite
	}{
		4: {"pages", "only files", &agentv1.FoundSite{}},
		5: {"vite", "/assets/index-", &agentv1.FoundSite{Framework: "vite", Assets: "assets", Index: true}},
	} {
		image := workload.BuiltImage(app, int(number), commit)
		t.Cleanup(func() { _ = client.RemoveImage(context.Background(), image) })
		mu.Lock()
		desired = &agentv1.DesiredState{Builder: desired.Builder, Builds: []*agentv1.Build{{
			Workload: app, Number: number, Repository: repo, Commit: commit,
			Dockerfile: "Dockerfile", Context: "internal/build/testdata/" + c.context, Image: image,
		}}}
		mu.Unlock()
		if !r.Pass(ctx) {
			t.Fatalf("the runner did not take build #%d", number)
		}
		s := status(number)
		if s.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
			t.Fatalf("build #%d is %s: %q\n%s", number, s.GetState(), s.GetMessage(), s.GetLogTail())
		}
		found := s.GetSite()
		if found == nil || found.GetFramework() != c.want.GetFramework() || found.GetAssets() != c.want.GetAssets() || found.GetIndex() != c.want.GetIndex() {
			t.Fatalf("%s: found %v, want %v in some folder\n%s", c.context, found, c.want, s.GetLogTail())
		}
		out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--entrypoint", "cat", image, found.GetFolder()+"/index.html").CombinedOutput()
		if err != nil || !strings.Contains(string(out), c.page) {
			t.Errorf("%s: %s/index.html: %v: %s", c.context, found.GetFolder(), err, out)
		}
	}
}
