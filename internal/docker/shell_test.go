package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestInteractive(t *testing.T) {
	var mu sync.Mutex
	var created map[string]any
	var resized string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1.44/containers/c1/exec":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&created)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"Id":"e1"}`)
		case "POST /v1.44/exec/e1/start":
			if r.Header.Get("Upgrade") != "tcp" {
				t.Errorf("start without an upgrade: %v", r.Header)
			}
			var start map[string]any
			if err := json.NewDecoder(r.Body).Decode(&start); err != nil || start["Tty"] != true {
				t.Errorf("start %v, %v", start, err)
			}
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_ = rw.Flush()
			// A terminal: echo each line back in capitals until end of input.
			sc := bufio.NewScanner(rw)
			for sc.Scan() {
				_, _ = rw.WriteString(strings.ToUpper(sc.Text()) + "\r\n")
				_ = rw.Flush()
			}
		case "POST /v1.44/exec/e1/resize":
			mu.Lock()
			resized = r.URL.RawQuery
			mu.Unlock()
		case "GET /v1.44/exec/e1/json":
			_, _ = io.WriteString(w, `{"Running":false,"ExitCode":3}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	x, err := c.StartInteractive(ctx, "c1", InteractiveOptions{Cmd: []string{"sh"}, Env: []string{"TERM=xterm-256color"}, TTY: true, Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	mu.Lock()
	if created["Tty"] != true || created["AttachStdin"] != true || created["ConsoleSize"] == nil {
		t.Errorf("created %v", created)
	}
	mu.Unlock()
	if _, err := io.WriteString(x, "echo hi\n"); err != nil {
		t.Fatal(err)
	}
	if err := x.Resize(ctx, 40, 120); err != nil {
		t.Fatal(err)
	}
	if err := x.CloseInput(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(x)
	if err != nil || string(out) != "ECHO HI\r\n" {
		t.Fatalf("output %q, %v", out, err)
	}
	if code, err := x.Wait(ctx); err != nil || code != 3 {
		t.Fatalf("exit %d, %v", code, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if resized != "h=40&w=120" {
		t.Errorf("resize %q", resized)
	}
}
