package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUpgradeCommand(t *testing.T) {
	var polls atomic.Int32
	var started string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/upgrade":
			b, _ := io.ReadAll(r.Body)
			started = string(b)
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"id":"u1","from":"v1.0.0","to":"v1.1.0","state":"downloading"}`)
		case "GET /api/v1/upgrade":
			switch n := polls.Add(1); {
			case n == 1:
				_, _ = io.WriteString(w, `{"version":"v1.0.0","status":{"id":"u1","from":"v1.0.0","to":"v1.1.0","state":"upgrading","step":"Saving slipd's database"},"servers":[]}`)
			case n <= 4:
				// slipd restarts.
				w.WriteHeader(http.StatusBadGateway)
			case n == 5:
				_, _ = io.WriteString(w, `{"version":"v1.1.0","status":{"id":"u1","from":"v1.0.0","to":"v1.1.0","state":"upgrading_servers","step":"Upgrading the first server",
					"servers":[{"node_id":"n1","hostname":"web-1","state":"upgrading"},{"node_id":"n2","hostname":"web-2","state":"waiting"}]},"servers":[]}`)
			default:
				_, _ = io.WriteString(w, `{"version":"v1.1.0","status":{"id":"u1","from":"v1.0.0","to":"v1.1.0","state":"servers_stopped","message":"web-2's new agent did not connect again",
					"servers":[{"node_id":"n1","hostname":"web-1","state":"done"},{"node_id":"n2","hostname":"web-2","state":"rolled_back","message":"did not connect again"}]},"servers":[]}`)
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()

	c := &client{base: srv.URL, token: "t", http: srv.Client()}
	var out strings.Builder
	st := upgradeStatus{}
	if err := c.do(http.MethodPost, "/api/v1/upgrade", map[string]string{"version": "v1.1.0"}, &st); err != nil || st.ID != "u1" {
		t.Fatalf("start: %v %+v", err, st)
	}
	if !strings.Contains(started, `"version":"v1.1.0"`) {
		t.Errorf("sent %s", started)
	}
	err := followUpgrade(c, "u1", &out, 0, 10e9)
	if err == nil || !strings.Contains(out.String(), "Saving slipd's database") || !strings.Contains(out.String(), "slipd is restarting") ||
		!strings.Contains(out.String(), "web-1: upgrading") || !strings.Contains(out.String(), "web-2: rolled back: did not connect again") ||
		!strings.Contains(out.String(), "stopped at a server") || strings.Contains(out.String(), "web-2: waiting") {
		t.Errorf("follow (%v):\n%s", err, out.String())
	}
}

func TestShowUpgrade(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"version":"v1.0.0","latest":{"version":"v1.2.0"},"available":true,
			"servers":[{"node_id":"n1","hostname":"web-1","version":"v1.0.0","connected":true},{"node_id":"n2","hostname":"web-2","version":"v0.9.0","connected":true}]}`)
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "upgrade")
	if code != 0 || !strings.Contains(out, "v1.2.0 is available") || !strings.Contains(out, "behind slipd") || !strings.Contains(out, "slip upgrade servers") {
		t.Errorf("upgrade (%d):\n%s", code, out)
	}
}
