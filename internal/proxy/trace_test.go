package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestOnlyFollowedRequestsAreNumbered(t *testing.T) {
	of := func(every int, opts Options) string {
		raw, err := Config([]Route{{Domain: "a.test", Upstream: "a:80", TraceEvery: every}}, opts)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if got := of(0, Options{}); strings.Contains(got, traceHeader) || strings.Contains(got, traceServer) {
		t.Errorf("nobody asked: %s", got)
	}
	if got := of(16, Options{Traces: "unix//run/dokforge/traces.sock", TracePort: 4318}); !strings.Contains(got, `^(0.)(.{6})`) || !strings.Contains(got, `":4318"`) {
		t.Errorf("one in 16: %s", got)
	}
}

// TestNumbersWithCaddy asks a real Caddy, whose program DOKFORGE_CADDY names.
func TestNumbersWithCaddy(t *testing.T) {
	bin := os.Getenv("DOKFORGE_CADDY")
	if bin == "" {
		t.Skip("set DOKFORGE_CADDY to a caddy program")
	}
	free := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		return ln.Addr().String()
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Join(r.Header.Values("Traceparent"), ","))
	}))
	defer app.Close()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, r.Header.Get(traceFrom)+" sent "+string(body))
	}))
	defer agent.Close()
	addr, receiver := free(), free()
	_, port, _ := net.SplitHostPort(receiver)
	upstream := strings.TrimPrefix(app.URL, "http://")
	route := func(host string, every int) map[string]any {
		return map[string]any{"match": []any{map[string]any{"host": []string{host}}}, "handle": handlers(Route{Upstream: upstream, TraceEvery: every}, "")}
	}
	taking := traceReceiver(strings.TrimPrefix(agent.URL, "http://"), 0)
	taking["listen"] = []string{"127.0.0.1:" + port}
	cfg, err := json.Marshal(map[string]any{
		"admin": map[string]any{"disabled": true},
		"apps": map[string]any{"http": map[string]any{"servers": map[string]any{
			"s": map[string]any{"listen": []string{addr}, "automatic_https": map[string]any{"disable": true},
				"routes": []any{route("all.test", 1), route("some.test", 4), route("none.test", 0)}},
			"t": taking,
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "caddy.json")
	if err := os.WriteFile(file, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	cmd := exec.Command(bin, "run", "--config", file)
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir)
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ask := func(method, at, host, body string, headers ...string) string {
		t.Helper()
		var last error
		for range 50 {
			req, err := http.NewRequest(method, "http://"+at, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = host
			for i := 0; i < len(headers); i += 2 {
				req.Header.Set(headers[i], headers[i+1])
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				last = err
				time.Sleep(100 * time.Millisecond)
				continue
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			return string(got)
		}
		t.Fatalf("%v\n%s", last, logs.String())
		return ""
	}
	number := regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-0([01])$`)
	seen := map[string]bool{}
	for range 40 {
		m := number.FindStringSubmatch(ask(http.MethodGet, addr, "all.test", ""))
		// The first step has the end of the request's own number.
		if m == nil || seen[m[1]] || !strings.HasSuffix(m[1], m[2]) || m[3] != "1" {
			t.Fatalf("a request of an app that is followed: %v", m)
		}
		seen[m[1]] = true
	}
	followed := 0
	for range 400 {
		m := number.FindStringSubmatch(ask(http.MethodGet, addr, "some.test", ""))
		if m == nil {
			t.Fatal("a request without a number")
		}
		if m[3] == "1" {
			followed++
		}
	}
	if followed < 60 || followed > 145 {
		t.Errorf("one in 4 of 400: %d", followed)
	}
	const given = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	if got := ask(http.MethodGet, addr, "all.test", "", "Traceparent", given); got != given {
		t.Errorf("one that has a number: %q", got)
	}
	if got := ask(http.MethodGet, addr, "all.test", "", "Traceparent", "nonsense"); !number.MatchString(got) {
		t.Errorf("nonsense as its number: %q", got)
	}
	if got := ask(http.MethodGet, addr, "none.test", ""); got != "" {
		t.Errorf("an app that is not followed: %q", got)
	}
	// An app cannot say it is another one.
	if got := ask(http.MethodPost, receiver+"/v1/traces", "dokforge-proxy", "steps", traceFrom, "10.9.9.9"); got != "127.0.0.1 sent steps" {
		t.Errorf("what an app sent: %q", got)
	}
	if got := ask(http.MethodGet, receiver+"/v1/traces", "dokforge-proxy", ""); !strings.HasPrefix(got, "Only traces") {
		t.Errorf("reading: %q", got)
	}
}
