package reconcile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// fromSibling asks for domain's front page from a container on the proxy's
// network, using the wget of the proxy's image.
func fromSibling(ctx context.Context, t *testing.T, client *docker.Client, nodeID, network, domain string) string {
	t.Helper()
	cs, err := client.ListContainers(ctx, map[string]string{LabelProxy: nodeID})
	if err != nil || len(cs) != 1 {
		t.Fatalf("the proxy container: %v, %v", cs, err)
	}
	d, err := client.InspectContainer(ctx, cs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(500 * time.Millisecond) {
		out, err = exec.CommandContext(ctx, "docker", "run", "--rm", "--network", network,
			"--add-host", domain+":"+d.IP(network), "--entrypoint", "wget", DefaultProxyImage,
			"-q", "-O-", "--no-check-certificate", "https://"+domain+"/").CombinedOutput()
		if err == nil {
			return strings.TrimSpace(string(out))
		}
	}
	t.Fatalf("wget from the proxy's network: %v: %s", err, out)
	return ""
}

// TestDomainRulesAndMaintenanceAgainstRealDocker sends requests through a
// real Caddy with redirects, basic auth, response headers and maintenance
// mode. It runs when DOKFORGE_DOCKER_TESTS=1.
func TestDomainRulesAndMaintenanceAgainstRealDocker(t *testing.T) {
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
	nodeID := "test-" + suffix
	network := "dokforge-test-" + suffix
	dir := t.TempDir() // before the cleanup below, so it is removed after it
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
		if err := client.RemoveNetwork(bg, network); err != nil {
			t.Errorf("cleanup network: %v", err)
		}
	})

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	httpsPort := freePort(t)
	app := "edge-" + suffix
	spec := workload.Spec{
		Name:    app,
		Image:   "busybox:1.37",
		Command: []string{"sh", "-c", "mkdir -p /www/api && echo hello-dokforge > /www/index.html && echo hello-api > /www/api/index.html && exec httpd -f -p 8080 -h /www"},
	}
	desired := Desired{Known: true, Generation: 1, Workloads: []workload.Spec{spec}}
	w := &Workloads{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Network: network, Log: log, StopTimeout: time.Second, PullTimeout: 2 * time.Minute,
	}
	var status *agentv1.ProxyStatus
	p := &Proxy{
		Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Dir: dir, Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: freePort(t), HTTPSPort: httpsPort, Serving: w.Serving,
		OnStatus: func(st *agentv1.ProxyStatus) { status = st },
		Log:      log, PullTimeout: 2 * time.Minute,
	}
	pass := func() {
		t.Helper()
		if err := errors.Join(w.Reconcile(ctx), p.Reconcile(ctx)); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
			t.Fatalf("proxy status = %v", status)
		}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte("correct-horse"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	plain, ruled, locked, moved := app+".localhost", "ruled-"+app+".localhost", "locked-"+app+".localhost", "moved-"+app+".localhost"
	split := "split-" + app + ".localhost"
	route := func(domain string) *agentv1.Route { return &agentv1.Route{Domain: domain, Workload: app, Port: 8080} }
	ruledRoute := route(ruled)
	ruledRoute.Redirects = []*agentv1.Redirect{
		{From: "/old", To: "/new", Status: 302},
		{From: "/blog/*", To: "https://example.com/news/*", Status: 301},
		{From: "/from/*", To: "/*", Status: 308},
	}
	ruledRoute.Headers = []*agentv1.HeaderRule{
		{Action: "set", Name: "X-Dokforge-Test", Value: "{env.HOSTNAME}"},
		{Action: "add", Name: "X-Dokforge-Added", Value: "yes"},
		{Action: "remove", Name: "Last-Modified"},
	}
	lockedRoute := route(locked)
	lockedRoute.Protected = true
	lockedRoute.BasicAuth = []*agentv1.BasicAuthAccount{{Username: "ada", PasswordHash: string(hash)}}
	// Nothing serves this one: its redirect answers all the same.
	movedRoute := &agentv1.Route{Domain: moved, Workload: "none-" + suffix, Port: 8080,
		Redirects: []*agentv1.Redirect{{From: "/*", To: "https://example.com/*", Status: 301}}}
	// Only this one's paths have an app: at the path, and with it cut off.
	splitRoute := &agentv1.Route{Domain: split, Workload: "none-" + suffix, Port: 8080, Protected: true, BasicAuth: lockedRoute.BasicAuth,
		Paths: []*agentv1.PathRoute{
			{Path: "/cut", Strip: true, Route: &agentv1.Route{Workload: app, Port: 8080}},
			{Path: "/api", Route: &agentv1.Route{Workload: app, Port: 8080}},
			{Path: "/gone", Route: &agentv1.Route{Port: 80}},
		}}
	desired.Routes = []*agentv1.Route{route(plain), ruledRoute, lockedRoute, movedRoute, splitRoute}
	pass()
	expectPage(ctx, t, httpsPort, plain)

	// ask sends one request, without following redirects, until ok accepts
	// the answer: certificates and reloads take a moment.
	ask := func(domain, path, user, password string, ok func(*http.Response, string) bool) (*http.Response, string) {
		t.Helper()
		c := edgeClient(httpsPort, domain)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		var last string
		for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(500 * time.Millisecond) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if user != "" {
				req.SetBasicAuth(user, password)
			}
			resp, err := c.Do(req)
			if err != nil {
				last = err.Error()
				continue
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if ok(resp, string(body)) {
				return resp, string(body)
			}
			last = resp.Status + " " + resp.Header.Get("Location") + " " + string(body)
		}
		t.Fatalf("https://%s%s: unexpected answer: %s", domain, path, last)
		return nil, ""
	}
	status200 := func(r *http.Response, _ string) bool { return r.StatusCode == http.StatusOK }
	code := func(want int) func(*http.Response, string) bool {
		return func(r *http.Response, _ string) bool { return r.StatusCode == want }
	}

	for _, c := range []struct {
		domain, path string
		status       int
		location     string
	}{
		{ruled, "/old?x=1", 302, "/new?x=1"},
		{ruled, "/blog/a/b?y=2", 301, "https://example.com/news/a/b?y=2"},
		{ruled, "/blog", 301, "https://example.com/news"},
		// A doubled slash must not send the visitor to another host. Caddy
		// merges it as it strips the prefix.
		{ruled, "/from//evil.example", 308, "https://" + ruled + "/evil.example"},
		{moved, "/a?b=1", 301, "https://example.com/a?b=1"},
	} {
		resp, _ := ask(c.domain, c.path, "", "", code(c.status))
		if got := resp.Header.Get("Location"); got != c.location {
			t.Errorf("%s%s: Location %q, want %q", c.domain, c.path, got, c.location)
		}
	}

	// Headers change for the app's responses; the domain without rules
	// shows what the app sends.
	unruled, _ := ask(plain, "/", "", "", status200)
	if unruled.Header.Get("Last-Modified") == "" || unruled.Header.Get("X-Dokforge-Test") != "" {
		t.Errorf("headers of the plain domain: %v", unruled.Header)
	}
	changed, _ := ask(ruled, "/", "", "", status200)
	if h := changed.Header; h.Get("X-Dokforge-Test") != "{env.HOSTNAME}" || h.Get("X-Dokforge-Added") != "yes" || h.Get("Last-Modified") != "" {
		t.Errorf("headers = %v", h)
	}

	// Basic auth: 401 without the password or with a wrong one, 200 with it.
	resp, _ := ask(locked, "/", "", "", code(http.StatusUnauthorized))
	if !strings.HasPrefix(resp.Header.Get("Www-Authenticate"), "Basic") {
		t.Errorf("Www-Authenticate = %q", resp.Header.Get("Www-Authenticate"))
	}
	ask(locked, "/", "ada", "wrong-password", code(http.StatusUnauthorized))
	if _, body := ask(locked, "/", "ada", "correct-horse", status200); strings.TrimSpace(body) != "hello-dokforge" {
		t.Errorf("body = %q", body)
	}

	// Each path goes to its own app, behind the domain's password.
	ask(split, "/api/", "", "", code(http.StatusUnauthorized))
	for _, c := range []struct {
		path   string
		status int
		body   string
	}{
		{"/api/", 200, "hello-api"},
		{"/cut", 200, "hello-dokforge"},
		{"/cut/api/", 200, "hello-api"},
		{"/CUT/api/", 200, "hello-api"},
		{"/gone/x", 503, "Nothing is running here yet."},
		{"/apix", 503, "Nothing is running here yet."},
		{"/", 503, "Nothing is running here yet."},
	} {
		if _, body := ask(split, c.path, "ada", "correct-horse", code(c.status)); strings.TrimSpace(body) != c.body {
			t.Errorf("%s%s answered %q, want %q", split, c.path, body, c.body)
		}
	}

	// Maintenance mode answers 503 while the app runs.
	maintained := func(allow ...string) {
		r := route(plain)
		r.Maintenance = &agentv1.Maintenance{Title: "Back soon", Message: "Moving {env.HOSTNAME} house.", RetryAfterSeconds: 120, Allow: allow}
		desired.Routes = []*agentv1.Route{r}
		desired.Generation++
		pass()
	}
	page := func(r *http.Response, body string) bool {
		return r.StatusCode == http.StatusServiceUnavailable && strings.Contains(body, "Back soon")
	}
	expectMaintenance := func() {
		t.Helper()
		resp, body := ask(plain, "/anything", "", "", page)
		if resp.Header.Get("Retry-After") != "120" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			t.Errorf("headers = %v", resp.Header)
		}
		if !strings.Contains(body, "Moving {env.HOSTNAME} house.") {
			t.Errorf("page = %s", body)
		}
	}
	maintained()
	expectMaintenance()
	maintained("203.0.113.0/24")
	expectMaintenance()
	// This test's requests come through Docker's port proxy, from the
	// network's gateway, as those of visitors whose address it hides do:
	// not even a list of everyone lets them in.
	maintained("0.0.0.0/0", "::/0")
	expectMaintenance()
	// A visitor whose own address the proxy sees, here another container on
	// its network, gets through.
	if got := fromSibling(ctx, t, client, nodeID, network, plain); got != "hello-dokforge" {
		t.Errorf("an allowed visitor got %q", got)
	}

	// And while the app's containers are gone.
	desired.Workloads = nil
	maintained()
	expectMaintenance()
}
