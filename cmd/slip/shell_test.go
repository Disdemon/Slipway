package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/websocket"
)

func TestShellCommand(t *testing.T) {
	var query, auth string
	ws := websocket.Handler(func(conn *websocket.Conn) {
		var refuse bool
		if r := conn.Request(); r.URL.Query().Get("console") == "1" {
			refuse = true
		}
		if refuse {
			_ = websocket.JSON.Send(conn, shellMessage{Error: "web is not a database Slipway runs, so it has no console"})
			return
		}
		_ = websocket.JSON.Send(conn, shellMessage{Session: "s1", Command: []string{"cat"}})
		var got []byte
		for {
			var m shellMessage
			if err := websocket.JSON.Receive(conn, &m); err != nil {
				return
			}
			b, _ := base64.StdEncoding.DecodeString(m.Binary)
			got = append(got, b...)
			if m.EOF {
				_ = websocket.JSON.Send(conn, shellMessage{Output: base64.StdEncoding.EncodeToString([]byte(strings.ToUpper(string(got))))})
				code := 4
				_ = websocket.JSON.Send(conn, shellMessage{Exit: &code})
				return
			}
		}
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects/shop/services/web/shell" {
			http.Error(w, `{"error":"there is no service web"}`, http.StatusNotFound)
			return
		}
		query, auth = r.URL.RawQuery, r.Header.Get("Authorization")
		ws.ServeHTTP(w, r)
	}))
	defer srv.Close()
	t.Setenv("SLIP_TOKEN", "slp_test")
	shellIsTerm = func() bool { return false }
	shellStdin = strings.NewReader("hello\n")

	out, code := runCLI(t, srv, "shell", "--project", "shop", "--environment", "staging", "web", "--", "cat", "-n")
	if code != 4 || out != "HELLO\n" {
		t.Fatalf("shell (%d): %q", code, out)
	}
	if auth != "Bearer slp_test" || !strings.Contains(query, "environment=staging") || !strings.Contains(query, "tty=0") {
		t.Errorf("query %q, auth %q", query, auth)
	}
	if q := strings.Split(query, "&"); !slices.Contains(q, "cmd=cat") || !slices.Contains(q, "cmd=-n") {
		t.Errorf("command in %q", query)
	}

	if out, code := runCLI(t, srv, "shell", "--project", "shop", "--console", "web"); code != 1 || !strings.Contains(out, "has no console") {
		t.Errorf("console (%d): %q", code, out)
	}
	if out, code := runCLI(t, srv, "shell", "--project", "shop", "api"); code != 1 || !strings.Contains(out, "there is no service web") {
		t.Errorf("unknown service (%d): %q", code, out)
	}
	if out, code := runCLI(t, srv, "shell", "--console", "web", "--", "ls"); code == 0 || !strings.Contains(out, "not both") {
		t.Errorf("both (%d): %q", code, out)
	}
}
