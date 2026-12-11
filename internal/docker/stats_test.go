package docker

import (
	"context"
	"io"
	"net/http"
	"testing"
)

func TestStats(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.44/containers/web1/stats" || r.URL.Query().Get("stream") != "false" || r.URL.Query().Get("one-shot") != "true" {
			t.Errorf("unexpected %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"cpu_stats":{"cpu_usage":{"total_usage":5000000000}},
			"memory_stats":{"usage":300,"limit":1000,"stats":{"inactive_file":100}},
			"networks":{"eth0":{"rx_bytes":10,"tx_bytes":20},"eth1":{"rx_bytes":1,"tx_bytes":2}}}`)
	})
	s, err := c.Stats(context.Background(), "web1")
	if err != nil {
		t.Fatal(err)
	}
	want := Stats{CPUTotal: 5_000_000_000, MemoryUsed: 200, MemoryLimit: 1000, NetRx: 11, NetTx: 22}
	if s != want {
		t.Fatalf("stats = %+v, want %+v", s, want)
	}
}

func TestStatsCgroupV1Cache(t *testing.T) {
	raw := statsJSON{}
	raw.MemoryStats.Usage = 500
	raw.MemoryStats.Stats = map[string]uint64{"total_inactive_file": 200, "inactive_file": 50}
	if got := raw.stats().MemoryUsed; got != 300 {
		t.Fatalf("used = %d, want 300", got)
	}
}
