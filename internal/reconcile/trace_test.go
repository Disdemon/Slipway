package reconcile

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// tracingRuntime also looks into images, and copies packages out of them.
type tracingRuntime struct {
	*fakeRuntime
	env   []string
	files []string
	code  int
}

func (f *tracingRuntime) ImageEnv(context.Context, string) ([]string, error) { return f.env, nil }

func (f *tracingRuntime) PathExists(_ context.Context, _, path string) (bool, error) {
	return slices.Contains(f.files, path), nil
}

func (f *tracingRuntime) WaitContainer(_ context.Context, id string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cfg := f.containers[id].cfg
	return f.code, os.WriteFile(filepath.Join(cfg.HostConfig.Mounts[0].Source, "from"), []byte(cfg.Cmd[1]), 0o644)
}

func tracingOn(t *testing.T, env, files []string) (*Workloads, *tracingRuntime) {
	f := &tracingRuntime{fakeRuntime: newFakeRuntime(), env: env, files: files}
	f.networks["none"] = true
	return &Workloads{Runtime: f, NodeID: "n1", TraceDir: t.TempDir(), Desired: func() Desired { return Desired{} }, Log: slog.New(slog.DiscardHandler)}, f
}

func traced(w *Workloads, tr workload.Trace, env ...string) docker.ContainerConfig {
	cfg := docker.ContainerConfig{Image: "app:1", Env: env, Labels: map[string]string{}}
	w.addTrace(context.Background(), workload.Spec{Name: "web", Image: "app:1", Trace: &tr}, "app:1", &cfg)
	return cfg
}

func TestAddTraceFindsTheLanguage(t *testing.T) {
	for name, c := range map[string]struct {
		env, files []string
		trace      workload.Trace
		language   string
		want       []string
	}{
		"node's own image": {env: []string{"PATH=/bin", "NODE_VERSION=24.1.0"}, language: "node",
			want: []string{"NODE_OPTIONS=--require /dokforge-trace-node/autoinstrumentation.js"}},
		"node of a build":                    {files: []string{"/mise/installs/node", "/usr/bin/python3"}, language: "node"},
		"debian with python for its own use": {files: []string{"/usr/local/bin/node", "/usr/bin/python3"}, language: "node"},
		"only the system's python":           {files: []string{"/usr/bin/python3"}, language: "python"},
		"python on alpine": {env: []string{"PYTHON_VERSION=3.13", "PYTHONPATH=/lib"}, files: []string{"/lib/ld-musl-x86_64.so.1"}, language: "python",
			want: []string{"PYTHONPATH=/dokforge-trace-python/opentelemetry/instrumentation/auto_instrumentation:/lib:/dokforge-trace-python"}},
		"java": {env: []string{"JAVA_HOME=/opt/java/openjdk", "JAVA_TOOL_OPTIONS=-Xmx1g"}, language: "java",
			want: []string{"JAVA_TOOL_OPTIONS=-Xmx1g -javaagent:/dokforge-trace-java/javaagent.jar"}},
		".NET on alpine": {env: []string{"DOTNET_VERSION=10"}, files: []string{"/lib/ld-musl-aarch64.so.1"}, language: "dotnet",
			want: []string{"CORECLR_PROFILER_PATH=/dokforge-trace-dotnet/linux-musl/OpenTelemetry.AutoInstrumentation.Native.so"}},
		"two of them":    {env: []string{"NODE_VERSION=24", "PYTHON_VERSION=3.13"}, language: "node,python"},
		"nothing known":  {language: "own"},
		"told which":     {env: []string{"NODE_VERSION=24"}, trace: workload.Trace{Language: "python"}, language: "python"},
		"does it itself": {env: []string{"NODE_VERSION=24"}, trace: workload.Trace{Language: workload.TraceOwn}, language: "own"},
	} {
		w, f := tracingOn(t, c.env, c.files)
		cfg := traced(w, c.trace)
		if got := cfg.Labels[LabelTrace]; got != c.language || cfg.Labels[LabelTraceProblem] != "" {
			t.Errorf("%s: %q, want %q (%s)", name, got, c.language, cfg.Labels[LabelTraceProblem])
		}
		for _, kv := range append(c.want, "OTEL_EXPORTER_OTLP_ENDPOINT=http://dokforge-proxy:4318", "OTEL_TRACES_SAMPLER_ARG=1") {
			if !slices.Contains(cfg.Env, kv) {
				t.Errorf("%s: no %s in %q", name, kv, cfg.Env)
			}
		}
		// What the image sets is not set again.
		if slices.ContainsFunc(cfg.Env, func(kv string) bool { return strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "NODE_VERSION=") }) {
			t.Errorf("%s: the image's own variables: %q", name, cfg.Env)
		}
		mounts := 0
		if c.language != "own" {
			mounts = strings.Count(c.language, ",") + 1
		}
		if len(cfg.HostConfig.Mounts) != mounts {
			t.Errorf("%s: %+v", name, cfg.HostConfig.Mounts)
		}
		for _, m := range cfg.HostConfig.Mounts {
			if raw, err := os.ReadFile(filepath.Join(m.Source, "from")); err != nil || !m.ReadOnly || strings.Contains(name, "python on alpine") != strings.Contains(string(raw), "musl") {
				t.Errorf("%s: %+v %s %v", name, m, raw, err)
			}
		}
		if len(f.containers) != 0 {
			t.Errorf("%s: %d containers are left", name, len(f.containers))
		}
	}
}

func TestAddTraceLeavesTheAppAlone(t *testing.T) {
	node := []string{"NODE_VERSION=24"}
	w, _ := tracingOn(t, node, nil)
	cfg := traced(w, workload.Trace{Every: 16}, "NODE_OPTIONS=--max-old-space-size=512", "OTEL_SERVICE_NAME=mine")
	if !slices.Contains(cfg.Env, "NODE_OPTIONS=--max-old-space-size=512 --require /dokforge-trace-node/autoinstrumentation.js") ||
		!slices.Contains(cfg.Env, "OTEL_SERVICE_NAME=mine") || !slices.Contains(cfg.Env, "OTEL_TRACES_SAMPLER_ARG=0.0625") {
		t.Errorf("the app's own variables: %q", cfg.Env)
	}
	// One that sends them elsewhere goes on doing so.
	cfg = traced(w, workload.Trace{}, "OTEL_EXPORTER_OTLP_ENDPOINT=https://traces.example.com")
	if len(cfg.Env) != 1 || len(cfg.HostConfig.Mounts) != 0 || cfg.Labels[LabelTraceProblem] == "" {
		t.Errorf("elsewhere: %+v", cfg)
	}
	// Without the package it runs all the same, and says why nothing comes.
	w, f := tracingOn(t, node, nil)
	f.failPull = true
	cfg = traced(w, workload.Trace{})
	if len(cfg.HostConfig.Mounts) != 0 || !strings.Contains(cfg.Labels[LabelTraceProblem], "pull access denied") {
		t.Errorf("no package: %+v", cfg)
	}
	w, f = tracingOn(t, node, nil)
	f.code = 1
	if cfg = traced(w, workload.Trace{}); len(cfg.HostConfig.Mounts) != 0 || cfg.Labels[LabelTraceProblem] == "" {
		t.Errorf("half a package: %+v", cfg)
	}
	if left, _ := os.ReadDir(w.TraceDir); len(left) != 0 {
		t.Errorf("half a package is left: %v", left)
	}
}

func TestTracePackagesAreTidied(t *testing.T) {
	w, f := tracingOn(t, []string{"NODE_VERSION=24"}, nil)
	for _, v := range []string{"node-0.1.0", "node-0.2.0", "python-0.1"} {
		if err := os.Mkdir(filepath.Join(w.TraceDir, v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var using docker.Container
	raw, _ := json.Marshal(map[string]any{"Id": "x", "State": "running", "Labels": map[string]string{LabelManaged: "true"},
		"Mounts": []any{map[string]string{"Source": filepath.Join(w.TraceDir, "node-0.2.0")}}})
	if err := json.Unmarshal(raw, &using); err != nil {
		t.Fatal(err)
	}
	f.containers["x"] = &fakeContainer{Container: using}
	traced(w, workload.Trace{})
	left, _ := os.ReadDir(w.TraceDir)
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	_, version := docker.SplitTag(NodeKitImage)
	if want := []string{"node-0.2.0", "node-" + version, "python-0.1"}; !slices.Equal(names, want) {
		t.Errorf("left: %v, want %v", names, want)
	}
	// The second time nothing is pulled or copied.
	calls := len(f.calls)
	traced(w, workload.Trace{})
	if more := f.calls[calls:]; slices.ContainsFunc(more, func(c string) bool { return strings.Contains(c, "pull") || strings.Contains(c, "trace-package") }) {
		t.Errorf("again: %v", more)
	}
}

func TestSenders(t *testing.T) {
	f := newFakeRuntime()
	add := func(id, name, ip, state string, labels map[string]string) {
		all := map[string]string{LabelManaged: "true", LabelNode: "n1", LabelWorkload: name}
		maps.Copy(all, labels)
		var c docker.Container
		raw, _ := json.Marshal(map[string]any{"Id": id, "State": state, "Labels": all,
			"NetworkSettings": map[string]any{"Networks": map[string]any{"net": map[string]string{"IPAddress": ip}}}})
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		f.containers[id] = &fakeContainer{Container: c}
	}
	add("a", "web", "10.0.0.2", "running", map[string]string{LabelTrace: "node", LabelTraceProblem: "p"})
	add("b", "quiet", "10.0.0.3", "running", nil)
	add("c", "gone", "10.0.0.4", "exited", map[string]string{LabelTrace: "node"})
	s := &Senders{Runtime: f, NodeID: "n1"}
	for ip, want := range map[string]string{"10.0.0.2": "web", "::ffff:10.0.0.2": "web", "10.0.0.3": "", "10.0.0.4": "", "junk": "", "": ""} {
		if got := s.Workload(context.Background(), ip); got != want {
			t.Errorf("%s: %q, want %q", ip, got, want)
		}
	}
	if l, p := s.How("web"); l != "node" || p != "p" {
		t.Errorf("how: %q %q", l, p)
	}
}
