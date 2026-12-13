package main

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer slp_x" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"sign in first"}`)
			return
		}
		_, _ = io.WriteString(w, `{"user":{"email":"ro@example.test","role":"viewer"}}`)
	}))
	defer srv.Close()

	if err := mcpCommand(&client{base: srv.URL, http: srv.Client()}, nil, strings.NewReader(""), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "slip login") {
		t.Fatalf("no token: %v", err)
	}
	if err := mcpCommand(&client{base: srv.URL, http: srv.Client(), token: "slp_bad"}, nil, strings.NewReader(""), io.Discard, io.Discard); err == nil {
		t.Fatal("bad token passed")
	}

	// A client's first messages on stdin, then it goes away.
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	}, "\n") + "\n"
	// Like a real client, keep stdin open until the answers are back.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- mcpCommand(&client{base: srv.URL, http: srv.Client(), token: "slp_x"}, nil, inR, outW, io.Discard)
	}()
	go func() { _, _ = io.WriteString(inW, in) }()
	var out bytes.Buffer
	sc := bufio.NewScanner(outR)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		out.WriteString(sc.Text() + "\n")
		if strings.Contains(sc.Text(), `"id":2`) {
			break
		}
	}
	_ = inW.Close()
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, `"name":"slipway"`) || !strings.Contains(got, `"get_logs"`) || strings.Contains(got, `"restart_service"`) {
		t.Fatalf("stdout %s", got)
	}
}
