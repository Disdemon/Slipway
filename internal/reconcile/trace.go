package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Recording what apps do for a request: OpenTelemetry's ready-made packages
// are mounted into the container, and tell it to send what they see to the
// edge proxy, which hands it to the agent. See
// docs/adr/0122-following-a-request.md.

// OpenTelemetry's packages for apps that do not record anything themselves.
const (
	NodeKitImage   = "ghcr.io/open-telemetry/opentelemetry-operator/autoinstrumentation-nodejs:0.84.1"
	PythonKitImage = "ghcr.io/open-telemetry/opentelemetry-operator/autoinstrumentation-python:0.67b1"
	JavaKitImage   = "ghcr.io/open-telemetry/opentelemetry-operator/autoinstrumentation-java:2.34.0"
	DotnetKitImage = "ghcr.io/open-telemetry/opentelemetry-operator/autoinstrumentation-dotnet:1.20.0"
)

const (
	// TraceSocket is the name, in the proxy's directory, of the socket the
	// agent takes spans on.
	TraceSocket = "traces.sock"
	// LabelTrace says what records a container's requests, as How returns it,
	// and LabelTraceProblem why nothing does.
	LabelTrace        = "dokforge.trace"
	LabelTraceProblem = "dokforge.trace-problem"
	// traceMount is where a package is in the container.
	traceMount = "/dokforge-trace-"
)

// traceRuntime is what preparing a package needs of Docker. *docker.Client
// implements it.
type traceRuntime interface {
	ImageEnv(ctx context.Context, ref string) ([]string, error)
	PathExists(ctx context.Context, containerID, path string) (bool, error)
	WaitContainer(ctx context.Context, id string) (int, error)
}

var _ traceRuntime = (*docker.Client)(nil)

// traceKit is one of the packages.
type traceKit struct {
	image string
	// from is what of the image is the package; musl is the same for images
	// with that C library, such as Alpine's, where it matters.
	from, musl string
	// has are the paths, and env the variables of the image, by which an app
	// in the language is known. The system's own copy does not count when
	// there is another language: other images bring one along.
	has, system []string
	env         []string
	// set changes the variables of the container for a package at dir.
	set func(env envList, dir string, musl bool)
}

var traceKits = map[string]traceKit{
	"node": {image: NodeKitImage, from: "/autoinstrumentation",
		has: []string{"/usr/local/bin/node", "/mise/installs/node", "/nodejs/bin/node"}, system: []string{"/usr/bin/node"}, env: []string{"NODE_VERSION"},
		set: func(env envList, dir string, _ bool) {
			env.join("NODE_OPTIONS", " ", "--require "+dir+"/autoinstrumentation.js")
			// Without these it asks clouds' addresses who they are, and
			// records every file and name looked up.
			env.set("OTEL_NODE_RESOURCE_DETECTORS", "env")
			env.set("OTEL_NODE_DISABLED_INSTRUMENTATIONS", "fs,dns,net")
		}},
	"python": {image: PythonKitImage, from: "/autoinstrumentation", musl: "/autoinstrumentation-musl",
		has: []string{"/usr/local/bin/python3", "/mise/installs/python", "/app/.venv/bin/python", "/opt/venv/bin/python"}, system: []string{"/usr/bin/python3"}, env: []string{"PYTHON_VERSION"},
		set: func(env envList, dir string, _ bool) {
			own := env["PYTHONPATH"]
			if own != "" {
				own += ":"
			}
			env["PYTHONPATH"] = dir + "/opentelemetry/instrumentation/auto_instrumentation:" + own + dir
		}},
	"java": {image: JavaKitImage, from: "/javaagent.jar",
		has: []string{"/opt/java/openjdk", "/mise/installs/java", "/usr/local/openjdk"}, system: []string{"/usr/lib/jvm", "/usr/bin/java"}, env: []string{"JAVA_HOME", "JAVA_VERSION"},
		set: func(env envList, dir string, _ bool) {
			env.join("JAVA_TOOL_OPTIONS", " ", "-javaagent:"+dir+"/javaagent.jar")
		}},
	"dotnet": {image: DotnetKitImage, from: "/autoinstrumentation",
		has: []string{"/usr/share/dotnet/dotnet", "/mise/installs/dotnet"}, system: []string{"/usr/bin/dotnet", "/usr/lib/dotnet"}, env: []string{"DOTNET_VERSION", "ASPNET_VERSION"},
		set: func(env envList, dir string, musl bool) {
			libs := "linux"
			if musl {
				libs = "linux-musl"
			}
			env.set("CORECLR_ENABLE_PROFILING", "1")
			env.set("CORECLR_PROFILER", "{918728DD-259F-4A6A-AC2B-B85E1B658318}")
			env.set("CORECLR_PROFILER_PATH", dir+"/"+libs+"/OpenTelemetry.AutoInstrumentation.Native.so")
			env.set("OTEL_DOTNET_AUTO_HOME", dir)
			env.join("DOTNET_STARTUP_HOOKS", ":", dir+"/net/OpenTelemetry.AutoInstrumentation.StartupHook.dll")
			env.join("DOTNET_ADDITIONAL_DEPS", ":", dir+"/AdditionalDeps")
			env.join("DOTNET_SHARED_STORE", ":", dir+"/store")
		}},
}

// muslLoaders are in images whose C library is musl.
var muslLoaders = []string{"/lib/ld-musl-x86_64.so.1", "/lib/ld-musl-aarch64.so.1"}

// envList are a container's variables, by name.
type envList map[string]string

// set gives a variable a value unless the app has its own.
func (e envList) set(name, value string) {
	if _, ok := e[name]; !ok {
		e[name] = value
	}
}

// join adds to a variable that is a list.
func (e envList) join(name, sep, value string) {
	if cur := strings.TrimSpace(e[name]); cur != "" {
		value = cur + sep + value
	}
	e[name] = value
}

func (e envList) list() []string {
	out := make([]string, 0, len(e))
	for k, v := range e {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

func readEnv(e envList, list []string) {
	for _, kv := range list {
		if k, v, ok := strings.Cut(kv, "="); ok {
			e[k] = v
		}
	}
}

// addTrace has a container about to be made record its requests, if the
// workload asks for that. Whatever goes wrong, the app runs: without being
// recorded, and with the reason on the container.
func (w *Workloads) addTrace(ctx context.Context, spec workload.Spec, image string, cfg *docker.ContainerConfig) {
	if spec.Trace == nil {
		return
	}
	own := envList{}
	readEnv(own, cfg.Env)
	for _, name := range []string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_ENDPOINT"} {
		if own[name] != "" {
			cfg.Labels[LabelTrace] = workload.TraceOwn
			cfg.Labels[LabelTraceProblem] = "The app sends what it records somewhere else: its variable " + name + " is set"
			return
		}
	}
	name := w.TraceTo
	if name == "" {
		name = DefaultProxyName
	}
	for k, v := range map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://" + net.JoinHostPort(name, strconv.Itoa(TracePort)),
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
		"OTEL_TRACES_EXPORTER":        "otlp",
		"OTEL_METRICS_EXPORTER":       "none",
		"OTEL_LOGS_EXPORTER":          "none",
		"OTEL_PROPAGATORS":            "tracecontext,baggage",
		"OTEL_SERVICE_NAME":           spec.Name,
		"OTEL_BSP_SCHEDULE_DELAY":     "2000",
		// The proxy chose already for a visitor's request. This is for what
		// an app does of its own accord.
		"OTEL_TRACES_SAMPLER":     "parentbased_traceidratio",
		"OTEL_TRACES_SAMPLER_ARG": strconv.FormatFloat(1/float64(spec.Trace.OneIn()), 'f', -1, 64),
	} {
		own.set(k, v)
	}
	cfg.Env = own.list()
	languages, err := w.addKits(ctx, spec, image, own, cfg)
	if err != nil {
		w.Log.Warn("an app's requests are not recorded in full", "workload", spec.Name, "err", err)
		cfg.Labels[LabelTraceProblem] = err.Error()
	}
	cfg.Labels[LabelTrace] = workload.TraceOwn
	if len(languages) > 0 {
		cfg.Labels[LabelTrace] = strings.Join(languages, ",")
	}
}

// addKits mounts the packages for the languages of an image.
func (w *Workloads) addKits(ctx context.Context, spec workload.Spec, image string, own envList, cfg *docker.ContainerConfig) ([]string, error) {
	if spec.Trace.Language == workload.TraceOwn {
		return nil, nil
	}
	rt, ok := w.Runtime.(traceRuntime)
	if !ok || w.TraceDir == "" {
		return nil, errors.New("this server's agent has no packages for recording apps")
	}
	set, err := rt.ImageEnv(ctx, image)
	if err != nil {
		return nil, fmt.Errorf("look at the app's image: %w", err)
	}
	languages, musl, err := w.lookForLanguage(ctx, rt, spec, image, set)
	if err != nil {
		return nil, fmt.Errorf("look at the app's image: %w", err)
	}
	// What the packages add to may be set by the image.
	env := envList{}
	readEnv(env, set)
	fromImage := envList{}
	readEnv(fromImage, set)
	for k, v := range own {
		env[k] = v
	}
	var mounts []docker.Mount
	for _, l := range languages {
		dir, err := w.traceKit(ctx, rt, l, musl)
		if err != nil {
			return nil, fmt.Errorf("prepare the package that records %s apps: %w", l, err)
		}
		kit := traceKits[l]
		kit.set(env, traceMount+l, musl)
		mounts = append(mounts, docker.Mount{Type: "bind", Source: dir, Target: traceMount + l, ReadOnly: true})
	}
	// What the image sets it sets by itself.
	for k, v := range fromImage {
		if _, mine := own[k]; !mine && env[k] == v {
			delete(env, k)
		}
	}
	cfg.Env = env.list()
	cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, mounts...)
	return languages, nil
}

// lookForLanguage says what an image's app may be written in, unless the
// workload says it, and whether its C library is musl.
func (w *Workloads) lookForLanguage(ctx context.Context, rt traceRuntime, spec workload.Spec, image string, env []string) (languages []string, musl bool, err error) {
	name := "dokforge-" + spec.Name + "-look"
	labels := map[string]string{LabelManaged: "true", LabelNode: w.NodeID, LabelWorkload: spec.Name}
	left, err := w.Runtime.ListContainers(ctx, labels)
	if err != nil {
		return nil, false, err
	}
	for _, c := range left {
		if c.Name() == name { // the agent stopped while it looked
			if err := w.Runtime.RemoveContainer(ctx, c.ID); err != nil {
				return nil, false, err
			}
		}
	}
	// It never starts: Docker shows an image's files only in a container.
	id, err := w.Runtime.CreateContainer(ctx, name, docker.ContainerConfig{Image: image, Entrypoint: []string{"/none"},
		Labels: labels, HostConfig: docker.HostConfig{NetworkMode: "none"}})
	if err != nil {
		return nil, false, err
	}
	defer func() {
		if err := w.Runtime.RemoveContainer(context.WithoutCancel(ctx), id); err != nil {
			w.Log.Warn("remove the container an image was looked at in", "workload", spec.Name, "container", short(id), "err", err)
		}
	}()
	has := func(paths []string) bool {
		for _, p := range paths {
			ok, herr := rt.PathExists(ctx, id, p)
			if herr != nil {
				err = herr
			}
			if ok {
				return true
			}
		}
		return false
	}
	musl = has(muslLoaders)
	if l := spec.Trace.Language; l != "" {
		return []string{l}, musl, err
	}
	for _, l := range workload.TraceLanguages {
		kit := traceKits[l]
		if slices.ContainsFunc(env, func(kv string) bool {
			k, _, _ := strings.Cut(kv, "=")
			return slices.Contains(kit.env, k)
		}) || has(kit.has) {
			languages = append(languages, l)
		}
	}
	if len(languages) > 0 {
		return languages, musl, err
	}
	for _, l := range workload.TraceLanguages {
		if has(traceKits[l].system) {
			languages = append(languages, l)
		}
	}
	return languages, musl, err
}

// traceKit makes sure that a package is on this server, and returns its
// folder.
func (w *Workloads) traceKit(ctx context.Context, rt traceRuntime, language string, musl bool) (string, error) {
	w.kits.Lock()
	defer w.kits.Unlock()
	kit := traceKits[language]
	from, folder := kit.from, language
	if musl && kit.musl != "" {
		from, folder = kit.musl, folder+"-musl"
	}
	_, version := docker.SplitTag(kit.image)
	folder += "-" + version
	dir := filepath.Join(w.TraceDir, folder)
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	}
	if err := w.EnsureImage(ctx, kit.image, ""); err != nil {
		return "", err
	}
	// Under its name only once it is whole.
	fresh := filepath.Join(w.TraceDir, ".new")
	if err := os.RemoveAll(fresh); err != nil {
		return "", err
	}
	if err := os.MkdirAll(fresh, 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(fresh)
	// Whoever the app runs as reads it.
	if err := os.Chmod(fresh, 0o755); err != nil {
		return "", err
	}
	const name = "dokforge-trace-package"
	labels := map[string]string{LabelManaged: "true", LabelNode: w.NodeID, LabelTracePackage: "true"}
	left, err := w.Runtime.ListContainers(ctx, labels)
	if err != nil {
		return "", err
	}
	for _, c := range left {
		if err := w.Runtime.RemoveContainer(ctx, c.ID); err != nil {
			return "", err
		}
	}
	if filepath.Ext(from) == "" {
		from += "/."
	}
	id, err := w.Runtime.CreateContainer(ctx, name, docker.ContainerConfig{Image: kit.image, Entrypoint: []string{"cp"},
		Cmd: []string{"-r", from, "/to/"}, Labels: labels,
		HostConfig: docker.HostConfig{NetworkMode: "none", Mounts: []docker.Mount{{Type: "bind", Source: fresh, Target: "/to"}}}})
	if err != nil {
		return "", err
	}
	defer func() { _ = w.Runtime.RemoveContainer(context.WithoutCancel(ctx), id) }()
	if err := w.Runtime.StartContainer(ctx, id); err != nil {
		return "", err
	}
	if code, err := rt.WaitContainer(ctx, id); err != nil || code != 0 {
		return "", cmpErr(err, fmt.Errorf("copying it ended with code %d", code))
	}
	if err := os.Rename(fresh, dir); err != nil {
		return "", err
	}
	w.Log.Info("a package that records apps is ready", "language", language, "version", version)
	w.tidyKits(ctx, language)
	return dir, nil
}

// LabelTracePackage marks the container a package is copied out of.
const LabelTracePackage = "dokforge.trace-package"

func cmpErr(err, or error) error {
	if err != nil {
		return err
	}
	return or
}

// tidyKits deletes older versions of a language's package that no container
// has mounted; w.kits is held.
func (w *Workloads) tidyKits(ctx context.Context, language string) {
	entries, err := os.ReadDir(w.TraceDir)
	if err != nil {
		return
	}
	containers, err := w.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true"})
	if err != nil {
		return
	}
	_, version := docker.SplitTag(traceKits[language].image)
	for _, e := range entries {
		dir := filepath.Join(w.TraceDir, e.Name())
		if !strings.HasPrefix(e.Name(), language+"-") || strings.HasSuffix(e.Name(), "-"+version) ||
			slices.ContainsFunc(containers, func(c docker.Container) bool {
				for _, m := range c.Mounts {
					if filepath.Clean(m.Source) == dir {
						return true
					}
				}
				return false
			}) {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			w.Log.Warn("delete an old package that recorded apps", "folder", e.Name(), "err", err)
		}
	}
}

// Senders knows which workload has an address and what records it, from the
// containers themselves.
type Senders struct {
	Runtime Runtime
	NodeID  string

	mu   sync.Mutex
	read time.Time
	at   map[netip.Addr]string
	how  map[string][2]string
}

// sendersFresh is how long what the containers said counts.
const sendersFresh = 5 * time.Second

func (s *Senders) refresh(ctx context.Context) {
	if time.Since(s.read) < sendersFresh {
		return
	}
	cs, err := s.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelNode: s.NodeID})
	if err != nil {
		return
	}
	s.read, s.at, s.how = time.Now(), map[netip.Addr]string{}, map[string][2]string{}
	for _, c := range cs {
		name, language := c.Labels[LabelWorkload], c.Labels[LabelTrace]
		if name == "" || language == "" || !c.Running() {
			continue
		}
		s.how[name] = [2]string{language, c.Labels[LabelTraceProblem]}
		for _, raw := range c.NetworkSettings.Networks {
			var n struct{ IPAddress string }
			if json.Unmarshal(raw, &n) != nil {
				continue
			}
			if a, err := netip.ParseAddr(n.IPAddress); err == nil {
				s.at[a.Unmap()] = name
			}
		}
	}
}

// Workload names the workload whose container has an address, or "".
func (s *Senders) Workload(ctx context.Context, address string) string {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh(ctx)
	return s.at[a.Unmap()]
}

// How says what records a workload's requests, and why nothing does.
func (s *Senders) How(name string) (language, problem string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh(ctx)
	h := s.how[name]
	return h[0], h[1]
}
