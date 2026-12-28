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

func TestFailoverCommand(t *testing.T) {
	failoverPoll = time.Millisecond
	run := func(stages []string, args ...string) (string, error) {
		n := 0
		var sent []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/v1/nodes" {
				_, _ = io.WriteString(w, `{"nodes":[{"id":"n1","hostname":"srv-1"},{"id":"n2","hostname":"srv-2"}]}`)
				return
			}
			if r.Method != http.MethodGet {
				b, _ := io.ReadAll(r.Body)
				sent = append(sent, r.Method+" "+r.URL.Path+" "+string(b))
			} else {
				n++
			}
			fmt.Fprintf(w, `{"name":"db","node_id":"n1","failover":%s}`, stages[min(max(n-1, 0), len(stages)-1)])
		}))
		defer srv.Close()
		var out bytes.Buffer
		err := failoverCommand(&client{base: srv.URL, token: "t", http: srv.Client()}, args, &out, &out)
		return strings.Join(sent, "\n") + "\n" + out.String(), err
	}
	want := func(out string, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(out, p) {
				t.Errorf("no %q in:\n%s", p, out)
			}
		}
	}
	const on = `{"stage":"on"},"failover_status":{"protected":true,"copies":[{"node_id":"n1","state":"main"},{"node_id":"n2","state":"in_step","behind_bytes":33554432}],"keepers":[{"state":"lost"}]}`
	out, err := run([]string{`{"stage":"preparing"}`, `{"stage":"switching"}`, `{"stage":"copying"}`, on}, "on", "--project", "shop", "--second", "srv-2", "db")
	if err != nil {
		t.Fatal(err)
	}
	want(out, `PUT /api/v1/projects/shop/services/db/failover {"second":"srv-2","third":""}`, "runs as before", "starts again", "is copied",
		"db survives the loss of a server", "srv-2", "in step, about 32", "a removed server")
	if _, err = run([]string{`{"stage":"off","message":"no room"}`}, "on", "--project", "shop", "db"); err == nil || !strings.Contains(err.Error(), "runs alone as before: no room") {
		t.Errorf("gave up: %v", err)
	}
	out, err = run([]string{`null`}, "status", "--project", "shop", "db")
	if err != nil {
		t.Fatal(err)
	}
	want(out, "db has one copy, on srv-1")
	out, err = run([]string{on}, "replace", "--project", "shop", "--lost", "srv-2", "db")
	if err != nil {
		t.Fatal(err)
	}
	want(out, `/failover/replace {"lost":"srv-2","to":""}`)
	if _, err := run([]string{on}, "sideways", "db"); err == nil {
		t.Error("an unknown word was taken")
	}
}
