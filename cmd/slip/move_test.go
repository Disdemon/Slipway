package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMoveCommand(t *testing.T) {
	movePoll = time.Millisecond
	const at = `"created_at":"2026-12-22T10:00:00Z","stopped_at":"2026-12-22T10:00:00Z"`
	steps := []string{
		`"status":"preparing"`,
		`"status":"copying","bytes":0,"total_bytes":1048576`,
		`"status":"copying","bytes":600000,"total_bytes":1048576`,
		`"status":"starting"`,
	}
	run := func(end string, args ...string) (string, error) {
		n := 0
		var posted []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			step := steps[0]
			switch {
			case r.URL.Path == "/api/v1/nodes":
				_, _ = io.WriteString(w, `{"nodes":[{"id":"n1","hostname":"srv-1"},{"id":"n2","hostname":"srv-2"}]}`)
				return
			case r.Method == http.MethodPost:
				b, _ := io.ReadAll(r.Body)
				posted = append(posted, r.URL.Path+" "+string(b))
				if strings.HasSuffix(r.URL.Path, "/cleanup") {
					step = `"status":"succeeded","cleanup":"deleting"`
				}
			default:
				if n++; n <= len(steps) {
					step = steps[n-1]
				} else {
					step = end
				}
			}
			fmt.Fprintf(w, `{"project":"shop","name":"db","node_id":"n1","moves":[{"number":3,"from_node":"n1","to_node":"n2",%s,%s}]}`, at, step)
		}))
		defer srv.Close()
		var out bytes.Buffer
		err := moveService(&client{base: srv.URL, token: "t", http: srv.Client()}, args, &out, &out)
		return strings.Join(posted, "\n") + "\n" + out.String(), err
	}
	want := func(out string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(out, p) {
				t.Errorf("no %q in:\n%s", p, out)
			}
		}
	}

	out, err := run(`"status":"succeeded","finished_at":"2026-12-22T10:00:42Z","cleanup":"kept","forwarding":true`, "--project", "shop", "db", "srv-2")
	if err != nil {
		t.Fatal(err)
	}
	want(out, `/api/v1/projects/shop/services/db/move {"to":"srv-2","use_copy":false}`, "from srv-1 to srv-2", "still runs", "50% of", "Starting it on srv-2",
		"offline for 42s", "srv-1 passes visitors on", "slip move --clean-up db")

	_, err = run(`"status":"failed","finished_at":"2026-12-22T10:00:42Z","message":"disk full"`, "--project", "shop", "db", "srv-2")
	if err == nil || !strings.Contains(err.Error(), "disk full") || !strings.Contains(err.Error(), "db is on srv-1") {
		t.Errorf("failed move: %v", err)
	}

	// One that did not start there goes back, and leaves its copy.
	steps[3] = `"status":"returning","message":"exit 1"`
	out, err = run(`"status":"failed","finished_at":"2026-12-22T10:00:42Z","message":"exit 1","cleanup":"kept"`, "--project", "shop", "db", "srv-2")
	want(out, "goes back to srv-1, once srv-2 has stopped it: exit 1")
	if err == nil || !strings.Contains(err.Error(), "srv-2 keeps its copy") {
		t.Errorf("returned move: %v", err)
	}
	if out, err = run("", "--project", "shop", "--cancel", "--force", "db"); err != nil {
		t.Fatal(err)
	}
	want(out, `/move/cancel {"force":true}`)
	steps[1] = `"status":"copying","use_copy":true`
	out, err = run(`"status":"succeeded","finished_at":"2026-12-22T10:00:42Z","cleanup":"kept","stray":true,"use_copy":true`, "--project", "shop", "--use-copy", "db", "srv-2")
	if err != nil {
		t.Fatal(err)
	}
	want(out, `"use_copy":true}`, "Stopping it on srv-1", "slip move --clean-up --force db")
	if _, err = run("", "--project", "shop", "--force", "db", "srv-2"); err == nil {
		t.Error("--force with a move")
	}

	if out, err = run("", "--project", "shop", "--clean-up", "db"); err != nil {
		t.Fatal(err)
	}
	want(out, `/move/cleanup {"force":false}`, "Deleting the old copy on srv-1")
	if _, err = run("", "--project", "shop", "db"); err == nil {
		t.Error("moved to nowhere")
	}
}
