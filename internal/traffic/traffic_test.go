package traffic

import (
	"math"
	"testing"
	"time"
)

func TestCounts(t *testing.T) {
	var c Counts
	for _, status := range []int{200, 204, 101, 301, 404, 0, 500, 503} {
		c.Add(status, 40, 10)
	}
	if c.OK != 3 || c.Redirects != 1 || c.ClientErrors != 2 || c.ServerErrors != 2 || c.Bytes != 80 || c.Requests() != 8 {
		t.Fatalf("counts = %+v", c)
	}
	// The WebSocket is not timed.
	if c.Latency[6] != 7 {
		t.Fatalf("latency = %v", c.Latency)
	}
	back := FromProto(c.Proto())
	if back != c {
		t.Fatalf("sent and read back: %+v, want %+v", back, c)
	}
	back.Merge(c)
	if back.Requests() != 16 || back.Latency[6] != 14 {
		t.Fatalf("merged = %+v", back)
	}
}

func TestQuantile(t *testing.T) {
	var c Counts
	if c.Quantile(0.95) != 0 {
		t.Fatal("no requests have a response time")
	}
	// 1 to 1000 ms, evenly: a quantile is near its share of 1000.
	for ms := 1; ms <= 1000; ms++ {
		c.Add(200, float64(ms), 0)
	}
	for _, q := range []float64{0.1, 0.5, 0.9, 0.95} {
		if got := c.Quantile(q); math.Abs(got-1000*q) > 2 {
			t.Errorf("quantile %v = %v", q, got)
		}
	}
	var slow Counts
	slow.Add(200, 1e6, 0)
	if got := slow.Quantile(0.5); got != 30_000 {
		t.Errorf("past the last bound = %v", got)
	}
}

func TestMeter(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 5, 0, 0, time.UTC)
	m := &Meter{Now: func() time.Time { return now }}
	minute := now.Add(-time.Minute).Unix()
	m.Count("web", now.Add(-time.Second), 200, 1, 0)
	m.Count("web", now.Add(time.Second), 200, 1, 0)
	m.Count("web", now.Add(-3*time.Hour), 200, 1, 0) // too old
	got := m.Take(minute)
	if len(got) != 1 || got[minute]["web"].Requests() != 1 {
		t.Fatalf("took %v", got)
	}
	// Read late: counted in the next minute, since that one was sent.
	m.Count("web", now.Add(-time.Second), 500, 1, 0)
	if got := m.Take(minute); len(got) != 0 {
		t.Fatalf("a minute was given out twice: %v", got)
	}
	if got := m.Take(minute + 60)[minute+60]["web"]; got.OK != 1 || got.ServerErrors != 1 {
		t.Fatalf("next minute = %+v", got)
	}
}

func TestPage(t *testing.T) {
	for in, want := range map[string]string{
		"":                "/",
		"/":               "/",
		"/orders/17":      "/orders/:id",
		"/orders/17/edit": "/orders/:id/edit",
		"/u/550e8400-e29b-41d4-a716-446655440000/": "/u/:id/",
		"/o/507f1f77bcf86cd799439011":              "/o/:id",
		"/i/cm4x8k2pq0001l508abcd":                 "/i/:id",
		"/api/v2/items":                            "/api/v2/items",
		"/blog/top-10-tips-for-2026":               "/blog/top-10-tips-for-2026",
		"/assets/index-BSSEBcQE.js":                "/assets/index-BSSEBcQE.js",
		"/documentation/getting-started":           "/documentation/getting-started",
		"/feedface":                                "/feedface",
	} {
		if got := Page(in); got != want {
			t.Errorf("Page(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Page("/" + string(make([]byte, 500))); len(got) > maxPath+3 {
		t.Errorf("a long path is %d long", len(got))
	}
}
