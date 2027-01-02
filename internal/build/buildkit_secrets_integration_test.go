package build

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestBuildSecretsAgainstRealDocker builds with a variable and a secret, with
// a real BuildKit daemon, and checks that a step reads the secret, that the
// secret is in neither the image, its history nor the build log, and that
// changing it runs the steps again. It runs as TestBuildKitAgainstRealDocker
// does, and needs the docker command to look inside the images.
func TestBuildSecretsAgainstRealDocker(t *testing.T) {
	repo, commit := os.Getenv("DOKFORGE_BUILD_TEST_REPO"), os.Getenv("DOKFORGE_BUILD_TEST_COMMIT")
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" || repo == "" || commit == "" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1, DOKFORGE_BUILD_TEST_REPO and DOKFORGE_BUILD_TEST_COMMIT to build with real BuildKit")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("docker: %v", err)
	}

	random := func() string {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		return hex.EncodeToString(b)
	}
	suffix := random()
	nodeID, name := "test-"+suffix, "dokforge-secrets-test-"+suffix
	var images []string
	t.Cleanup(func() {
		bg := context.Background()
		cs, err := client.ListContainers(bg, map[string]string{LabelBuildKit: nodeID})
		if err != nil {
			t.Errorf("cleanup: %v", err)
		}
		for _, c := range cs {
			_ = client.RemoveContainer(bg, c.ID)
		}
		for _, image := range images {
			_ = client.RemoveImage(bg, image)
		}
		if err := client.RemoveVolume(bg, name); err != nil {
			t.Errorf("cleanup volume: %v", err)
		}
	})

	// A comma, spaces, an equals sign and quotes must arrive as they are.
	const plain = `hello, world=1 "quoted"`
	first, second := "first-"+random(), "second-"+random()
	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:])
	}

	var desired *agentv1.DesiredState
	var token string
	never := make(chan struct{})
	r := &Runner{
		Docker: client, NodeID: nodeID, Name: name, Volume: name,
		ConfigDir: t.TempDir(), hubMirror: "mirror.gcr.io",
		Current: func() *agentv1.DesiredState { return desired },
		Changed: func() <-chan struct{} { return never },
		// Stands in for dokd: the keys change with the values, as its do.
		Secrets: func(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) {
			return &agentv1.GetBuildSecretsResponse{
				Variables: []*agentv1.BuildVariable{
					{Name: "BUILD_TOKEN", Value: token, Secret: true},
					{Name: "PLAIN_VALUE", Value: plain},
				},
				VariablesKey: sum("variables" + token + plain)[:32],
				SecretsKey:   sum("secrets" + token)[:32],
			}, nil
		},
		Log:          slog.New(slog.NewTextHandler(os.Stderr, nil)),
		ReadyTimeout: 2 * time.Minute, PullTimeout: 5 * time.Minute,
	}

	number := uint64(0)
	build := func(dir, builder, value string) string {
		t.Helper()
		number++
		app := "default-secrets-" + suffix
		image := workload.BuiltImage(app, int(number), commit)
		images = append(images, image)
		token = value
		desired = &agentv1.DesiredState{
			Builder: &agentv1.BuilderSettings{CpuMillis: 2000, MemoryBytes: 2 << 30},
			Builds: []*agentv1.Build{{
				Workload: app, Number: number, Repository: repo, Commit: commit, Builder: builder,
				Dockerfile: "Dockerfile", Context: dir, Image: image, Variables: true,
			}},
		}
		if !r.Pass(ctx) {
			t.Fatalf("the runner did not take build #%d", number)
		}
		for _, s := range r.Statuses() {
			if s.GetNumber() != number {
				continue
			}
			log := s.GetLogTail()
			if s.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
				t.Fatalf("build #%d is %s: %s\n%s", number, s.GetState(), s.GetMessage(), log)
			}
			if strings.Contains(log, first) || strings.Contains(log, second) {
				t.Fatalf("build #%d's log shows the secret:\n%s", number, log)
			}
			return image
		}
		t.Fatalf("no status for build #%d", number)
		return ""
	}
	logOf := func() string {
		for _, s := range r.Statuses() {
			if s.GetNumber() == number {
				return s.GetLogTail()
			}
		}
		return ""
	}

	// check reads what a build's steps recorded and looks for the secret.
	check := func(image, dir, value string) (stamp string) {
		t.Helper()
		if got := strings.TrimSpace(imageFile(t, ctx, client, image, dir+"token.sha256")); got != sum(value) {
			t.Fatalf("%s: a step read a secret with hash %q, want %q", image, got, sum(value))
		}
		if got := imageFile(t, ctx, client, image, dir+"plain"); got != plain {
			t.Errorf("%s: a step got the variable %q, want %q", image, got, plain)
		}
		saved := savedImageHas(t, ctx, image, first, second, sum(value))
		// The hash shows that the search reaches the layers' contents.
		if !saved[sum(value)] {
			t.Fatalf("%s: the search of the saved image did not find a file it holds", image)
		}
		if saved[first] || saved[second] {
			t.Fatalf("%s: the secret is in the image", image)
		}
		out, err := exec.CommandContext(ctx, "docker", "history", "--no-trunc", "--format", "{{.CreatedBy}}", image).CombinedOutput()
		if err != nil {
			t.Fatalf("docker history: %v\n%s", err, out)
		}
		if strings.Contains(string(out), first) || strings.Contains(string(out), second) {
			t.Fatalf("%s: the secret is in the image's history:\n%s", image, out)
		}
		return imageFile(t, ctx, client, image, dir+"stamp")
	}

	for _, c := range []struct{ context, builder, dir string }{
		{"internal/build/testdata/secrets", BuilderDockerfile, "/"},
		{"internal/build/testdata/secrets-zero", BuilderRailpack, "/app/"},
	} {
		image := build(c.context, c.builder, first)
		if !strings.Contains(logOf(), "token is "+masked) {
			t.Errorf("%s: the log does not show the step's masked output:\n%s", c.builder, logOf())
		}
		stamp := check(image, c.dir, first)
		if c.builder == BuilderDockerfile {
			if got := strings.TrimSpace(imageFile(t, ctx, client, image, "/file.sha256")); got != sum(first) {
				t.Errorf("the secret's file had hash %q, want %q", got, sum(first))
			}
		}
		// The same values reuse the cache, or the next check proves nothing.
		if again := check(build(c.context, c.builder, first), c.dir, first); again != stamp {
			t.Errorf("%s: the same build ran its steps again", c.builder)
		}
		// A new secret runs the steps again, which read the new value.
		if changed := check(build(c.context, c.builder, second), c.dir, second); c.builder == BuilderDockerfile && changed == stamp {
			t.Errorf("%s: a changed secret reused a step's old result", c.builder)
		}
	}
}

// imageFile returns the contents of a file in image.
func imageFile(t *testing.T, ctx context.Context, client *docker.Client, image, path string) string {
	t.Helper()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	id, err := client.CreateContainer(ctx, "dokforge-secrets-read-"+hex.EncodeToString(b), docker.ContainerConfig{Image: image})
	if err != nil {
		t.Fatalf("create a container of %s: %v", image, err)
	}
	defer func() { _ = client.RemoveContainer(context.Background(), id) }()
	archive, err := client.ArchiveFrom(ctx, id, path)
	if err != nil {
		t.Fatalf("read %s from %s: %v", path, image, err)
	}
	defer archive.Close()
	tr := tar.NewReader(archive)
	if _, err := tr.Next(); err != nil {
		t.Fatalf("read %s from %s: %v", path, image, err)
	}
	data, err := io.ReadAll(tr)
	if err != nil {
		t.Fatalf("read %s from %s: %v", path, image, err)
	}
	return string(data)
}

// savedImageHas saves image as docker save writes it, its config and every
// layer, and reports which of the needles are anywhere in it.
func savedImageHas(t *testing.T, ctx context.Context, image string, needles ...string) map[string]bool {
	t.Helper()
	cmd := exec.CommandContext(ctx, "docker", "save", image)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("docker save: %v", err)
	}
	found := map[string]bool{}
	tr := tar.NewReader(out)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the saved image: %v", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		br := bufio.NewReader(tr)
		var r io.Reader = br
		magic, _ := br.Peek(4)
		switch {
		case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
			if r, err = gzip.NewReader(br); err != nil {
				t.Fatalf("unpack %s: %v", h.Name, err)
			}
		case bytes.Equal(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
			t.Fatalf("%s is compressed with zstd, which this test cannot look inside", h.Name)
		}
		if err := search(r, needles, found); err != nil {
			t.Fatalf("read %s: %v", h.Name, err)
		}
	}
	_, _ = io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("docker save: %v\n%s", err, stderr.String())
	}
	return found
}

// search marks the needles that r holds, reading it in pieces.
func search(r io.Reader, needles []string, found map[string]bool) error {
	overlap := 0
	for _, n := range needles {
		overlap = max(overlap, len(n)-1)
	}
	buf := make([]byte, 0, 64<<10+overlap)
	for {
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		for _, needle := range needles {
			if bytes.Contains(buf, []byte(needle)) {
				found[needle] = true
			}
		}
		if len(buf) > overlap {
			buf = buf[:copy(buf, buf[len(buf)-overlap:])]
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
