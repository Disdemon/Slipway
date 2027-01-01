package beside

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
)

// An app made with Compose starts again after each clean-up that Docker has:
// those delete its stopped containers, its network, or both.
func TestAnAppStartsAgainAfterACleanUp(t *testing.T) {
	if os.Getenv("SLIPWAY_DOCKER_TESTS") != "1" {
		t.Skip("set SLIPWAY_DOCKER_TESTS=1 to clean up in Docker")
	}
	// Not named like Slipway's own, which it leaves alone.
	const project, network = "test-slipway-wiki", "test-slipway-wiki_default"
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	clean := func() {
		_ = exec.Command("docker", "rm", "-f", project+"-app-1", project+"-vpn-1", project+"-tool-1").Run()
		_ = exec.Command("docker", "network", "rm", network).Run()
	}
	clean()
	t.Cleanup(clean)
	label := "label=" + composeProject + "=" + project
	run("network", "create", "--label", composeProject+"="+project, "--subnet", "10.213.77.0/24", network)
	part := func(name string, more ...string) {
		t.Helper()
		args := append([]string{"run", "-d", "--init", "--name", project + "-" + name + "-1", "--restart", "unless-stopped",
			"--label", composeProject + "=" + project, "--label", composeService + "=" + name}, more...)
		run(append(args, "alpine:3.22", "sleep", "infinity")...)
	}
	part("vpn", "--network", network, "--network-alias", "gate")
	part("app", "--network", network, "--network-alias", "wiki", "--ip", "10.213.77.9")
	part("tool", "--network", "container:"+project+"-vpn-1")

	d, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	m, err := New("dokploy", d, "node-1", filepath.Join(t.TempDir(), "beside.json"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	parts := []App{{project, "vpn"}, {project, "app"}, {project, "tool"}}
	works := func(when string) {
		t.Helper()
		for _, c := range []string{"vpn", "app", "tool"} {
			if s := run("inspect", "--format", "{{.State.Status}} {{.HostConfig.RestartPolicy.Name}}", project+"-"+c+"-1"); s != "running unless-stopped" {
				t.Errorf("%s: %s is %s", when, c, s)
			}
		}
		// Each finds the others by the names and the address they had, also
		// the one in another's network.
		run("exec", project+"-app-1", "ping", "-c1", "-W2", "gate")
		if out := run("exec", project+"-tool-1", "ping", "-c1", "-W2", "wiki"); !strings.Contains(out, "10.213.77.9") {
			t.Errorf("%s: the app has another address: %s", when, out)
		}
		if got := run("network", "ls", "-q", "--filter", label); len(strings.Fields(got)) != 1 {
			t.Errorf("%s: the networks of the app are %q", when, got)
		}
	}
	works("before")
	for when, prune := range map[string][][]string{
		"nothing was deleted":      nil,
		"the network was deleted":  {{"network", "prune", "-f", "--filter", label}},
		"the containers, too":      {{"container", "prune", "-f", "--filter", label}, {"network", "prune", "-f", "--filter", label}},
		"the containers, but only": {{"container", "prune", "-f", "--filter", label}},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		for _, p := range parts {
			if err := m.Halt(ctx, p, time.Minute); err != nil {
				t.Fatal(when, err)
			}
		}
		if on := run("ps", "-q", "--filter", label); on != "" {
			t.Fatalf("%s: still running: %s", when, on)
		}
		for _, p := range prune {
			run(p...)
		}
		// The one in the network of another cannot be first, and then can.
		if err := m.Unhalt(ctx, parts[2]); err == nil {
			t.Error(when, "it started before the one whose network it is in")
		}
		for _, p := range parts {
			if err := m.Unhalt(ctx, p); err != nil {
				t.Fatal(when, err)
			}
		}
		works(when)
	}
}
