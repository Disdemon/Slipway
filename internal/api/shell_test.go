package api

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Disdemon/DokForge/internal/controlplane"
)

// fakeShell echoes what is typed, and ends with exit code 3 on "exit".
type fakeShell struct {
	out    chan []byte
	end    chan *controlplane.ShellEnd
	mu     sync.Mutex
	resize []int
	closed bool
}

func newFakeShell() *fakeShell {
	return &fakeShell{out: make(chan []byte, 16), end: make(chan *controlplane.ShellEnd, 1)}
}

func (f *fakeShell) SessionID() string     { return "sess1" }
func (f *fakeShell) CommandLine() []string { return []string{"/bin/sh"} }
func (f *fakeShell) Write(p []byte) (int, error) {
	f.out <- append([]byte(nil), p...)
	if strings.Contains(string(p), "exit\r") {
		f.end <- &controlplane.ShellEnd{ExitCode: 3}
	}
	return len(p), nil
}
func (f *fakeShell) Resize(rows, cols int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resize = []int{rows, cols}
	return nil
}
func (f *fakeShell) CloseInput() error { return nil }
func (f *fakeShell) Recv() ([]byte, *controlplane.ShellEnd, error) {
	select {
	case p := <-f.out:
		return p, nil, nil
	case e := <-f.end:
		return nil, e, nil
	}
}
func (f *fakeShell) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

func dialShell(t *testing.T, srv *httptest.Server, path string, header http.Header) (*websocket.Conn, error) {
	t.Helper()
	cfg, err := websocket.NewConfig(strings.Replace(srv.URL, "http", "ws", 1)+path, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Header = header
	return websocket.DialConfig(cfg)
}

func TestShellSession(t *testing.T) {
	cp := &fakeControlPlane{}
	sh := newFakeShell()
	var opened controlplane.ShellOptions
	cp.shell = func(o controlplane.ShellOptions) (controlplane.ShellSession, error) {
		opened = o
		return sh, nil
	}
	srv := httptest.NewServer(NewHandler(cp, Options{Auth: teamAuth(), Log: slog.New(slog.DiscardHandler)}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	// A session cookie from another site is refused, as is a Viewer.
	for _, c := range []struct{ cookie, origin string }{{"c-dev", "https://evil.example.com"}, {"c-dev", ""}, {"c-viewer", srv.URL}} {
		h := http.Header{"Cookie": {SessionCookie + "=" + c.cookie}}
		if c.origin != "" {
			h.Set("Origin", c.origin)
		}
		cfg, _ := websocket.NewConfig("ws://"+host+"/api/v1/projects/shop/services/web/shell", c.origin+"x")
		cfg.Header = h
		if c.origin == "" {
			cfg.Origin = nil
		}
		if _, err := websocket.DialConfig(cfg); err == nil {
			t.Errorf("%s from %q opened a shell", c.cookie, c.origin)
		}
	}
	// Without a WebSocket.
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/projects/shop/services/web/shell", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("plain GET: %v %v", resp, err)
	}

	ws, err := dialShell(t, srv, "/api/v1/projects/shop/services/web/shell?environment=staging&rows=24&cols=80",
		http.Header{"Cookie": {SessionCookie + "=c-dev"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	var m ShellMessage
	if err := websocket.JSON.Receive(ws, &m); err != nil || m.Session != "sess1" || !slices.Equal(m.Command, []string{"/bin/sh"}) {
		t.Fatalf("first message %+v %v", m, err)
	}
	if !opened.TTY || opened.Rows != 24 || opened.Cols != 80 || opened.Console {
		t.Errorf("opened %+v", opened)
	}
	// Typing, with a mistake fixed, an arrow key, and a password.
	for _, in := range []ShellMessage{
		{Input: "ls -la\x7f\x7fl\r"},
		{Resize: []int{40, 120}},
		{Input: "\x1b[Aecho hi\x03"},
		{Input: "PGPASSWORD=hunter2 psql\r"},
		{Binary: base64.StdEncoding.EncodeToString([]byte("exit\r"))},
	} {
		if err := websocket.JSON.Send(ws, in); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	var exit *int
	for exit == nil {
		var m ShellMessage
		if err := websocket.JSON.Receive(ws, &m); err != nil {
			t.Fatalf("receive: %v (output so far %q)", err, out.String())
		}
		b, _ := base64.StdEncoding.DecodeString(m.Output)
		out.Write(b)
		exit = m.Exit
	}
	if *exit != 3 || !strings.Contains(out.String(), "ls -la") {
		t.Errorf("exit %d, output %q", *exit, out.String())
	}

	// The audit log: who opened it, and the lines typed, secrets cut.
	var actions []string
	var closeDetails map[string]any
	for i := 0; i < 200; i++ {
		cp.auditMu.Lock()
		actions = actions[:0]
		for _, e := range cp.audits {
			actions = append(actions, e.Action)
			if e.Action == "service.shell.close" {
				_ = json.Unmarshal(e.Details, &closeDetails)
				if e.Actor != "dev@example.com" || e.Project != "shop" || e.Environment != "staging" || e.Target != "web" {
					t.Errorf("entry %+v", e)
				}
			}
		}
		cp.auditMu.Unlock()
		if closeDetails != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !slices.Equal(actions, []string{"service.shell.open", "service.shell.close"}) {
		t.Fatalf("audit %v", actions)
	}
	lines, _ := json.Marshal(closeDetails["lines"])
	if string(lines) != `["ls -l","PGPASSWORD=[redacted] psql","exit"]` || closeDetails["exit_code"] != float64(3) ||
		closeDetails["ended"] != "exited" || closeDetails["command"] != "shell" {
		t.Errorf("close details %v", closeDetails)
	}
	sh.mu.Lock()
	if !slices.Equal(sh.resize, []int{40, 120}) || !sh.closed {
		t.Errorf("resize %v, closed %v", sh.resize, sh.closed)
	}
	sh.mu.Unlock()

	// A service that cannot take a shell says why, and that is audited.
	cp.shell = nil
	ws, err = dialShell(t, srv, "/api/v1/projects/shop/services/web/shell", http.Header{"Authorization": {"Bearer " + testToken}})
	if err != nil {
		t.Fatal(err)
	}
	var refusal ShellMessage
	if err := websocket.JSON.Receive(ws, &refusal); err != nil || !strings.HasSuffix(refusal.Error, "the service has no running container on this server") ||
		refusal.Session != "" {
		t.Errorf("refusal %+v %v", refusal, err)
	}
	if err := websocket.JSON.Receive(ws, &refusal); err != io.EOF {
		t.Errorf("after the refusal: %v", err)
	}
}

func TestLineRecorder(t *testing.T) {
	l := newLineRecorder()
	l.input([]byte("cd /app\r"))
	l.output([]byte("$ "))
	l.input([]byte("git log\x15ls\r"))
	l.input([]byte("\x1b[A\x1bOB\r")) // history: nothing typed
	l.output([]byte("sudo psql\r\n[sudo] Password for app: "))
	l.input([]byte("s3cret\r"))
	l.output([]byte("$ "))
	l.input([]byte("curl -H 'Authorization: Bearer abc123' https://user:pw@example.com --password x -pfoo\r"))
	l.input([]byte("tail -f\x03"))
	lines, dropped := l.result()
	want := []string{"cd /app", "ls", "[a reply to a password prompt]",
		"curl -H 'Authorization: [redacted] [redacted] https://user:[redacted]@example.com --password [redacted] -p[redacted]"}
	if !slices.Equal(lines, want) || dropped != 0 {
		t.Errorf("lines\n%q\nwant\n%q", lines, want)
	}
	for range MaxShellLines + 3 {
		l.input([]byte("x\r"))
	}
	if lines, dropped := l.result(); len(lines) != MaxShellLines || dropped != 7 {
		t.Errorf("%d lines, %d dropped", len(lines), dropped)
	}
}
