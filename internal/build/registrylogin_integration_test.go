package build

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestRegistrySignInAgainstRealDocker pulls a private image with Docker and
// builds on it with BuildKit, from a real registry that asks for a password:
// without a sign-in, with a wrong one and with the right one. It runs when
// DOKFORGE_DOCKER_TESTS=1 and needs the docker command.
func TestRegistrySignInAgainstRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against a real Docker")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "dokforge-signin-test-" + hex.EncodeToString(b)
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", strings.Join(args[:min(len(args), 3)], " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	var containers, images []string
	t.Cleanup(func() {
		for _, c := range containers {
			_ = exec.Command("docker", "rm", "-fv", c).Run()
		}
		for _, i := range images {
			_ = exec.Command("docker", "rmi", i).Run()
		}
		_ = exec.Command("docker", "volume", "rm", name, name+"-images").Run()
	})
	port := func(container string) string {
		_, p, _ := strings.Cut(run("port", container, "5000/tcp"), ":")
		return strings.Fields(p)[0]
	}
	answers := func(url string, want int) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
			resp, err := http.Get(url)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == want {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s never answered %d: %v", url, want, err)
			}
		}
	}

	// The image goes in through a registry that lets anyone write, and comes
	// out through others on the same files that want a password.
	open := name + "-open"
	containers = append(containers, open)
	run("run", "-d", "--name", open, "-p", "127.0.0.1::5000", "-v", name+"-images:/var/lib/registry", registry.Image)
	answers("http://127.0.0.1:"+port(open)+"/v2/", http.StatusOK)
	base := "localhost:" + port(open) + "/acme/base:1"
	images = append(images, base)
	run("pull", "busybox:1.37")
	run("tag", "busybox:1.37", base)
	run("push", base)

	hash, err := bcrypt.GenerateFromPassword([]byte("right"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	guarded := func(container string, args ...string) {
		t.Helper()
		containers = append(containers, container)
		run(append(append([]string{"run", "-d", "--name", container, "-v", name + "-images:/var/lib/registry:ro",
			"-e", "REGISTRY_AUTH=htpasswd", "-e", "REGISTRY_AUTH_HTPASSWD_REALM=test", "-e", "REGISTRY_AUTH_HTPASSWD_PATH=/tmp/users",
			"-e", "USERS=bot:" + string(hash), "--entrypoint", "sh"}, args...),
			registry.Image, "-c", `printf '%s\n' "$USERS" > /tmp/users && exec registry serve /etc/distribution/config.yml`)...)
	}

	// Docker, as servers pull.
	private := name + "-private"
	guarded(private, "-p", "127.0.0.1::5000")
	answers("http://127.0.0.1:"+port(private)+"/v2/", http.StatusUnauthorized)
	image := "localhost:" + port(private) + "/acme/base:1"
	login := func(password string) imageauth.Login {
		return imageauth.Login{Address: imageauth.Host(image) + "/acme", Username: "bot", Password: password}
	}
	if err := client.PullImage(ctx, image); !imageauth.Denied(err) {
		t.Fatalf("pulled as anyone: %v", err)
	}
	if err := client.PullImageAs(ctx, image, login("wrong").Header()); !imageauth.Denied(err) {
		t.Fatalf("pulled with a wrong password: %v", err)
	}
	if err := client.PullImageAs(ctx, image, login("right").Header()); err != nil {
		t.Fatalf("pull: %v", err)
	}
	images = append(images, image)

	// BuildKit. The registry shares its container's network, where localhost
	// may answer without https.
	var desired atomic.Pointer[agentv1.DesiredState] // the last build's watcher may still read it
	var logins []*agentv1.RegistryLogin
	never := make(chan struct{})
	r := &Runner{
		Docker: client, NodeID: name, Name: name, Volume: name, SourceDir: t.TempDir(),
		Current: func() *agentv1.DesiredState { return desired.Load() },
		Changed: func() <-chan struct{} { return never },
		Secrets: func(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) {
			return &agentv1.GetBuildSecretsResponse{RegistryLogins: logins}, nil
		},
		Source: func(_ context.Context, _ string, _ uint64, w io.Writer) error {
			dockerfile := "FROM localhost:5000/acme/base:1\nRUN echo built > /made && ! grep -rs Ym90 /dev/shm\n"
			gz := gzip.NewWriter(w)
			tw := tar.NewWriter(gz)
			if err := tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o644, Size: int64(len(dockerfile))}); err != nil {
				return err
			}
			_, _ = io.WriteString(tw, dockerfile)
			if err := tw.Close(); err != nil {
				return err
			}
			return gz.Close()
		},
		Log:          slog.New(slog.NewTextHandler(os.Stderr, nil)),
		ReadyTimeout: 2 * time.Minute, PullTimeout: 5 * time.Minute,
	}
	containers = append(containers, name)
	number := uint64(0)
	build := func(password string) *agentv1.BuildStatus {
		t.Helper()
		number++
		logins = nil
		if password != "" {
			logins = []*agentv1.RegistryLogin{{Address: "localhost:5000/acme", Username: "bot", Password: password}}
		}
		out := workload.BuiltImage(name, int(number), strings.Repeat("a", 40))
		desired.Store(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{CpuMillis: 1000, MemoryBytes: 1 << 30}, Builds: []*agentv1.Build{{
			Workload: name, Number: number, Repository: "upload", Commit: strings.Repeat("a", 64), Builder: BuilderDockerfile, Dockerfile: "Dockerfile",
			Image: out, RegistryLogins: password != "",
		}}})
		if !r.Pass(ctx) {
			t.Fatal("the runner took no build")
		}
		st := r.Statuses()[0]
		if st.GetState() == agentv1.BuildState_BUILD_STATE_SUCCEEDED {
			images = append(images, out)
		}
		return st
	}
	build("") // starts BuildKit, whose network the registry joins
	inside := name + "-inside"
	guarded(inside, "--network", "container:"+name)
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
		out, _ := exec.CommandContext(ctx, "docker", "exec", inside, "wget", "-q", "-O-", "http://127.0.0.1:5000/v2/").CombinedOutput()
		if strings.Contains(string(out), "401") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the registry beside BuildKit does not answer: %s", out)
		}
	}
	for _, password := range []string{"", "wrong"} {
		if st := build(password); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "Settings → Registries") {
			t.Fatalf("with the password %q: %v %s\n%s", password, st.GetState(), st.GetMessage(), st.GetLogTail())
		}
	}
	if st := build("right"); st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
		t.Fatalf("build: %v %s\n%s", st.GetState(), st.GetMessage(), st.GetLogTail())
	}
	if out := run("exec", name, "sh", "-c", "ls /dev/shm/dokforge-auth"); out != "" {
		t.Fatalf("sign-ins left behind: %s", out)
	}
}
