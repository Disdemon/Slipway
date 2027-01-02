package reconcile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/logstore"
	recording "github.com/Disdemon/DokForge/internal/tracing"
	"github.com/Disdemon/DokForge/internal/workload"
)

const nodeApp = `
const http = require('http')
http.createServer(async (q, r) => {
  if (q.url === '/health') return r.end('ok')
  const a = await fetch('http://' + process.env.NEXT + ':8000/next?token=secret')
  r.end('node and ' + await a.text())
}).listen(8080)`

const pythonApp = `
from flask import Flask
app = Flask(__name__)
@app.get("/next")
def next(): return "python"
@app.get("/health")
def health(): return "ok"
app.run("0.0.0.0", 8000)`

const javaApp = `
import com.sun.net.httpserver.HttpServer;
public class App { public static void main(String[] a) throws Exception {
  HttpServer s = HttpServer.create(new java.net.InetSocketAddress(8080), 0);
  s.createContext("/", x -> { x.sendResponseHeaders(200, 4); x.getResponseBody().write("java".getBytes()); x.close(); });
  s.start(); } }`

// TestTraceAgainstRealDocker follows requests through apps in every language
// DokForge has a package for, none of which knows of it: a real Caddy numbers
// them, and OpenTelemetry's own packages record them. It runs when
// DOKFORGE_DOCKER_TESTS=1.
func TestTraceAgainstRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("docker: %v", err)
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	nodeID, network := "test-"+suffix, "dokforge-test-"+suffix
	dir := t.TempDir() // before the cleanup below, so it is removed after it
	t.Cleanup(func() {
		bg := context.Background()
		for _, labels := range []map[string]string{{LabelNode: nodeID}, {LabelProxy: nodeID}} {
			cs, err := client.ListContainers(bg, labels)
			if err != nil {
				t.Errorf("cleanup: %v", err)
			}
			for _, c := range cs {
				if t.Failed() {
					logs, _ := client.Logs(bg, c.ID, docker.LogOptions{Tail: 40})
					t.Logf("%s:\n%s", c.Name(), logs)
				}
				_ = client.RemoveContainer(bg, c.ID)
			}
		}
		// The packages are root's, as a container copied them.
		if out, err := exec.Command("docker", "run", "--rm", "-v", dir+":/dir", "busybox:1.37", "rm", "-rf", "/dir/packages").CombinedOutput(); err != nil {
			t.Errorf("cleanup packages: %v: %s", err, out)
		}
		if err := client.RemoveNetwork(bg, network); err != nil {
			t.Errorf("cleanup network: %v", err)
		}
	})

	name := func(l string) string { return l + "-" + suffix }
	trace := &workload.Trace{}
	health := func(path string, port int) *workload.HealthCheck {
		return &workload.HealthCheck{Path: path, Port: port, TimeoutSeconds: 180}
	}
	specs := []workload.Spec{
		{Name: name("python"), Image: "python:3.13-alpine", Trace: trace, Env: map[string]string{"APP": pythonApp}, Health: health("/health", 8000),
			Command: []string{"sh", "-c", `pip install -q --root-user-action=ignore flask && exec python -c "$APP"`}},
		{Name: name("node"), Image: "node:24-slim", Trace: trace, Env: map[string]string{"NEXT": name("python")}, Health: health("/health", 8080), Command: []string{"node", "-e", nodeApp}},
		{Name: name("java"), Image: "eclipse-temurin:21-jdk", Trace: trace, Env: map[string]string{"APP": javaApp}, Health: health("/", 8080),
			// Compiled first: the agent takes java App.java for a tool of the JDK
			// and stays off.
			Command: []string{"sh", "-c", `echo "$APP" > /tmp/App.java && javac -d /tmp /tmp/App.java && exec java -cp /tmp App`}},
		{Name: name("dotnet"), Image: "mcr.microsoft.com/dotnet/samples:aspnetapp", Trace: trace, Health: health("/", 8080)},
	}
	var routes []*agentv1.Route
	for _, l := range []string{"node", "java", "dotnet"} {
		routes = append(routes, &agentv1.Route{Domain: name(l) + ".localhost", Workload: name(l), Port: 8080, TraceEvery: 1})
	}
	desired := Desired{Known: true, Generation: 1, Workloads: specs, Routes: routes}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	httpsPort := freePort(t)
	proxyName := "dokforge-proxy-" + suffix
	w := &Workloads{Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired }, Network: network, Log: log, StopTimeout: time.Second,
		PullTimeout: 4 * time.Minute, TraceDir: filepath.Join(dir, "packages"), TraceTo: proxyName}
	p := &Proxy{Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired }, Dir: dir, Name: proxyName,
		Volume: "dokforge-proxy-test-" + suffix, Network: network, HTTPPort: freePort(t), HTTPSPort: httpsPort, Serving: w.Serving, Tracing: true,
		Log: log, PullTimeout: 2 * time.Minute}
	store, err := logstore.Open(filepath.Join(dir, "traces"))
	if err != nil {
		t.Fatal(err)
	}
	store.SetLimits(recording.Retention, recording.MaxBytes)
	defer store.Close()
	senders := &Senders{Runtime: client, NodeID: nodeID}
	same := func(s string) string { return s }
	rec := &recording.Recorder{Store: store, Sender: senders.Workload, Owner: same, Wanted: func(string) bool { return true }, How: senders.How, Log: log,
		Workloads: func(s string) []string { return []string{s} }}
	l, err := net.Listen("unix", filepath.Join(dir, TraceSocket))
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(filepath.Join(dir, TraceSocket), 0o666)
	go func() { _ = rec.Serve(ctx, l) }()

	if err := errors.Join(p.Reconcile(ctx), w.Reconcile(ctx), p.Reconcile(ctx)); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	for _, s := range specs {
		language, _, _ := strings.Cut(s.Name, "-")
		if got, problem := senders.How(s.Name); got != language || problem != "" {
			t.Errorf("%s is recorded by %q: %s", s.Name, got, problem)
		}
	}
	find := func(q *agentv1.TraceSearchRequest) []*agentv1.TraceSpan {
		for _, s := range specs {
			q.ServiceIds = append(q.ServiceIds, s.Name)
		}
		out, err := rec.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return out.GetSpans()
	}
	for _, language := range []string{"node", "java", "dotnet"} {
		domain := name(language) + ".localhost"
		c := edgeClient(httpsPort, domain)
		// The number comes back: the proxy's log has it.
		var got string
		var spans []*agentv1.TraceSpan
		for deadline := time.Now().Add(90 * time.Second); len(spans) == 0 && time.Now().Before(deadline); time.Sleep(time.Second) {
			resp, err := c.Get("https://" + domain + "/")
			if err != nil {
				got = err.Error()
				continue
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			got = resp.Status + " " + string(body[:min(len(body), 200)])
			time.Sleep(4 * time.Second) // apps send every two seconds
			for _, id := range numbersIn(t, filepath.Join(dir, AccessLogFile), domain) {
				for _, s := range find(&agentv1.TraceSearchRequest{TraceId: id}) {
					if s.GetKind() == recording.KindServer && s.GetWorkload() == name(language) {
						spans = find(&agentv1.TraceSearchRequest{TraceId: id})
					}
				}
			}
		}
		if len(spans) == 0 {
			t.Errorf("%s: nothing was recorded; its last answer: %s", language, got)
			continue
		}
		t.Logf("%s: %d steps", language, len(spans))
		if language != "node" {
			continue
		}
		var asked, answered bool
		for _, s := range spans {
			if strings.Contains(s.String(), "secret") {
				t.Errorf("a token was kept: %v", s)
			}
			asked = asked || s.GetWorkload() == name("node") && s.GetKind() == recording.KindClient
			answered = answered || s.GetWorkload() == name("python") && s.GetKind() == recording.KindServer
		}
		if !asked || !answered {
			t.Errorf("from Node.js to Python: asked %v, answered %v: %v", asked, answered, spans)
		}
	}
}

// numbersIn are the numbers the proxy gave a domain's recorded requests.
func numbersIn(t *testing.T, file, domain string) (out []string) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		if _, rest, ok := strings.Cut(line, `"trace":"00-`); ok && strings.Contains(line, domain) && strings.HasPrefix(rest[32:], "-") && rest[49:52] == `-01` {
			out = append(out, rest[:32])
		}
	}
	return out
}
