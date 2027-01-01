package logship

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/logstore"
	"github.com/Disdemon/DokForge/internal/reconcile"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestLogsAgainstRealDocker stores the output of real containers and the
// requests a real Caddy serves, across a replacement of the container. It
// runs when DOKFORGE_DOCKER_TESTS=1, as CI sets; it pulls busybox and caddy.
func TestLogsAgainstRealDocker(t *testing.T) {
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
	nodeID, network := "test-"+suffix, "dokforge-test-"+suffix
	dir := t.TempDir() // before the cleanup below, so it is removed after it
	t.Cleanup(func() {
		bg := context.Background()
		for _, labels := range []map[string]string{{reconcile.LabelNode: nodeID}, {reconcile.LabelProxy: nodeID}} {
			cs, err := client.ListContainers(bg, labels)
			if err != nil {
				t.Errorf("cleanup: %v", err)
				continue
			}
			for _, c := range cs {
				_ = client.RemoveContainer(bg, c.ID)
			}
		}
		if err := client.RemoveNetwork(bg, network); err != nil {
			t.Errorf("cleanup network: %v", err)
		}
	})

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	app := "it-" + suffix
	domain := app + ".localhost"
	spec := func(version string) workload.Spec {
		return workload.Spec{Name: app, Image: "busybox:1.37", Env: map[string]string{"V": version}, Command: []string{"sh", "-c",
			// A line longer than Docker writes in one piece, one of JSON on
			// stderr, and a last one on the way out.
			`trap 'echo goodbye-$V; exit 0' TERM
echo hello-$V
printf 'caf\351\n'
head -c 40000 /dev/zero | tr '\0' x; echo
echo "{\"level\":\"error\",\"version\":\"$V\"}" >&2
mkdir -p /www && echo ok > /www/index.html
httpd -f -p 8080 -h /www & wait`}}
	}
	desired := reconcile.Desired{Known: true, Generation: 1, HTTPLogs: true, Workloads: []workload.Spec{spec("one")},
		Routes: []*agentv1.Route{{Domain: domain, Workload: app, Port: 8080}}}

	store, err := logstore.Open(filepath.Join(dir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	proxyDir := filepath.Join(dir, "proxy")
	settings := &agentv1.LogSettings{Sources: []*agentv1.LogSource{{Workload: app, ServiceId: "svc_" + suffix}}}
	shipper := &Shipper{
		Docker: client, Store: store, Dir: filepath.Join(dir, "logs"),
		Labels:        map[string]string{reconcile.LabelManaged: "true", reconcile.LabelNode: nodeID},
		WorkloadLabel: reconcile.LabelWorkload,
		Settings:      func() *agentv1.LogSettings { return settings },
		Hosts:         func() map[string]string { return map[string]string{domain: app} },
		AccessLog:     filepath.Join(proxyDir, reconcile.AccessLogFile),
		Log:           log,
	}
	runCtx, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		shipper.Run(runCtx)
	}()
	defer func() {
		stop()
		<-stopped
	}()

	w := &reconcile.Workloads{
		Runtime: client, NodeID: nodeID, Desired: func() reconcile.Desired { return desired },
		Network: network, Log: log, StopTimeout: 5 * time.Second, PullTimeout: 2 * time.Minute,
		BeforeRemove: shipper.Finish,
	}
	httpsPort := testPort(t)
	p := &reconcile.Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() reconcile.Desired { return desired },
		Dir: proxyDir, Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: testPort(t), HTTPSPort: httpsPort, Log: log, PullTimeout: 2 * time.Minute,
	}
	pass := func() {
		t.Helper()
		if err := errors.Join(w.Reconcile(ctx), p.Reconcile(ctx)); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
	}
	pass()

	find := func(q logstore.Query) []logstore.Entry {
		t.Helper()
		q.Owner = "svc_" + suffix
		res, err := store.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return res.Entries
	}
	waitLines := func(what string, q logstore.Query, n int) []logstore.Entry {
		t.Helper()
		deadline := time.Now().Add(time.Minute)
		for {
			got := find(q)
			if len(got) >= n {
				return got
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d lines, want %d; all: %+v", what, len(got), n, find(logstore.Query{}))
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	waitLines("the first container's output", logstore.Query{Source: logstore.SourceApp}, 4)

	// A request with things that must not be written down.
	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: domain, InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, "127.0.0.1:"+strconv.Itoa(httpsPort))
		},
	}}
	deadline := time.Now().Add(90 * time.Second)
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+"/index.html?token=QUERYsecret", nil)
		req.Header.Set("Authorization", "Bearer HEADERsecret")
		req.Header.Set("Cookie", "session=COOKIEsecret")
		resp, err := hc.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no page: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	requests := waitLines("the request log", logstore.Query{Source: logstore.SourceHTTP,
		Fields: []logstore.Filter{{Field: "status", Op: "=", Value: "200"}}}, 1)
	if line := requests[0].Line; !strings.Contains(line, `"path":"/index.html"`) || !strings.Contains(line, `"host":"`+domain+`"`) {
		t.Errorf("request stored as %s", line)
	}
	raw, err := os.ReadFile(filepath.Join(proxyDir, reconcile.AccessLogFile))
	if err != nil {
		t.Fatalf("the proxy's log: %v", err)
	}
	for _, secret := range []string{"QUERYsecret", "HEADERsecret", "COOKIEsecret"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the proxy wrote %s down:\n%s", secret, raw)
		}
	}

	// A new version replaces the container: the old one's lines stay, the
	// last one included.
	before, err := client.ListContainers(ctx, map[string]string{reconcile.LabelNode: nodeID})
	if err != nil || len(before) != 1 {
		t.Fatalf("containers: %v %v", before, err)
	}
	desired.Workloads = []workload.Spec{spec("two")}
	desired.Generation = 2
	// A rollout may take more than one pass to remove the old container.
	for i := 0; ; i++ {
		pass()
		cs, err := client.ListContainers(ctx, map[string]string{reconcile.LabelNode: nodeID})
		if err != nil {
			t.Fatal(err)
		}
		if len(cs) == 1 && cs[0].ID != before[0].ID {
			break
		}
		if i > 60 {
			t.Fatalf("the old container is still there: %+v", cs)
		}
		time.Sleep(time.Second)
	}
	// The last line it writes on starting: the ones before it are stored too.
	waitLines("the new container's output", logstore.Query{Text: `"version":"two"`}, 1)
	for _, want := range []string{"hello-one", "goodbye-one", `"version":"one"`} {
		if got := find(logstore.Query{Text: want}); len(got) != 1 {
			t.Errorf("%q is stored %d times", want, len(got))
		}
	}
	// Latin-1 is stored as valid UTF-8.
	if got := find(logstore.Query{Text: "caf\uFFFD"}); len(got) != 2 {
		t.Errorf("the Latin-1 line: %+v", got)
	}
	long := find(logstore.Query{Text: "xxxxxxxx"})
	if len(long) == 0 || len(long[0].Line) != 40000 {
		t.Errorf("the long line: %d entries", len(long))
	}
	errs := find(logstore.Query{Fields: []logstore.Filter{{Field: "level", Op: "=", Value: "error"}}})
	if len(errs) != 2 || errs[0].Stream != logstore.Stderr {
		t.Errorf("JSON errors: %+v", errs)
	}
}

func testPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
