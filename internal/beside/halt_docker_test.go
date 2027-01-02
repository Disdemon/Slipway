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

	"github.com/Disdemon/DokForge/internal/docker"
)

// An app made with Compose starts again after each clean-up that Docker has:
// those delete its stopped containers, its network, its volumes, or all of it.
func TestAnAppStartsAgainAfterACleanUp(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to clean up in Docker")
	}
	// Not named like DokForge's own, which it leaves alone.
	const project, network, volume = "test-dokforge-wiki", "test-dokforge-wiki_default", "test-dokforge-wiki_files"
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
		held, _ := exec.Command("docker", "ps", "-aq", "--filter", "volume="+volume).Output()
		_ = exec.Command("docker", append([]string{"rm", "-f"}, strings.Fields(string(held))...)...).Run()
		_ = exec.Command("docker", "network", "rm", network).Run()
		_ = exec.Command("docker", "volume", "rm", volume).Run()
	}
	clean()
	t.Cleanup(clean)
	label := "label=" + composeProject + "=" + project
	run("network", "create", "--label", composeProject+"="+project, "--subnet", "10.213.77.0/24", network)
	run("volume", "create", "--label", composeProject+"="+project, volume)
	part := func(name string, more ...string) {
		t.Helper()
		args := append([]string{"run", "-d", "--init", "--name", project + "-" + name + "-1", "--restart", "unless-stopped",
			"--label", composeProject + "=" + project, "--label", composeService + "=" + name}, more...)
		run(append(args, "alpine:3.22", "sleep", "infinity")...)
	}
	part("vpn", "--network", network, "--network-alias", "gate")
	part("app", "--network", network, "--network-alias", "wiki", "--ip", "10.213.77.9", "--volume", volume+":/files")
	run("exec", project+"-app-1", "sh", "-c", "echo kept >/files/one")
	part("tool", "--network", "container:"+project+"-vpn-1")

	d, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	m, err := New("dokploy", d, "node-1", filepath.Join(t.TempDir(), "beside.json"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	// As the agent does, but nothing makes a pass: what is deleted right after
	// the app stopped must be safe already.
	keeper := &Keeper{Docker: d, Theirs: func() (images, volumes []string) {
		_, volumes = m.Halted()
		return nil, volumes // the image is another test's, too
	}, Log: slog.New(slog.DiscardHandler)}
	m.Secure = keeper.Secure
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
		if got := run("exec", project+"-app-1", "cat", "/files/one"); got != "kept" {
			t.Errorf("%s: its file says %q", when, got)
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
		"all, with the volumes":    {{"container", "prune", "-f", "--filter", label}, {"network", "prune", "-f", "--filter", label}, {"volume", "prune", "-a", "-f", "--filter", label}},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		for _, p := range parts {
			if _, err := m.Halt(ctx, p, time.Minute); err != nil {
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

// The other platform's proxy starts again after the clean-ups that it has for
// what is stopped: Coolify's deletes the networks, and Dokploy's the proxy too.
func TestTheOtherProxyStartsAgainAfterACleanUp(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to clean up in Docker")
	}
	const proxy, app, label = "test-other-proxy", "test-other-app", "test-other-proxy=1"
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	clean := func() {
		_ = exec.Command("docker", "rm", "-f", proxy, app).Run()
		_ = exec.Command("docker", "network", "rm", proxy, app).Run()
	}
	clean()
	t.Cleanup(clean)
	run("network", "create", "--label", label, proxy)
	run("network", "create", "--label", label, "--attachable", app)
	run("run", "-d", "--init", "--name", app, "--label", label, "--network", app, "alpine:3.22", "sleep", "infinity")
	run("run", "-d", "--init", "--name", proxy, "--label", label, "--restart", "unless-stopped", "--network", proxy, "alpine:3.22", "sleep", "infinity")
	run("network", "connect", app, proxy)

	d, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	m, err := New("coolify", d, "node-1", filepath.Join(t.TempDir(), "beside.json"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	m.Platform.Proxy = proxy
	prune := func(what string) { run(what, "prune", "-f", "--filter", "label="+label) }
	for _, c := range []struct {
		when string
		// The app moved over, so only the stopped proxy is on its network.
		moved bool
		prune []string
	}{
		{"nothing was deleted", false, nil},
		{"its own network was deleted", false, []string{"network"}},
		{"the network of an app that moved was deleted", true, []string{"network"}},
		{"the proxy was deleted, too", true, []string{"container", "network"}},
	} {
		if c.moved {
			_ = exec.Command("docker", "rm", "-f", app).Run()
		}
		if err := m.StopOld(t.Context()); err != nil {
			t.Fatal(c.when, err)
		}
		for _, p := range c.prune {
			prune(p)
		}
		if err := m.StartOld(t.Context()); err != nil {
			t.Fatalf("%s: %v", c.when, err)
		}
		if s := run("inspect", "--format", "{{.State.Status}} {{.HostConfig.RestartPolicy.Name}}", proxy); s != "running unless-stopped" {
			t.Errorf("%s: it is %s", c.when, s)
		}
		if on := run("inspect", "--format", "{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}", proxy); strings.TrimSpace(on) != app+" "+proxy {
			t.Errorf("%s: it is on %q", c.when, on)
		}
		if !c.moved {
			run("exec", proxy, "ping", "-c1", "-W2", app)
		}
	}
}
