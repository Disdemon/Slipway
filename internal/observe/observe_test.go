package observe

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/guard"
	"github.com/Disdemon/Slipway/internal/traffic"
)

func TestHostRead(t *testing.T) {
	proc := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(proc, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proc, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("stat", "cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 50 0 25 400 25 0 0 0 0 0\ncpu1 50 0 25 400 25 0 0 0 0 0\nintr 1\n")
	write("meminfo", "MemTotal:       4000 kB\nMemFree:         500 kB\nMemAvailable:   1000 kB\n")
	write("net/dev", `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:  999 1 0 0 0 0 0 0  999 1 0 0 0 0 0 0
  eth0: 1000 1 0 0 0 0 0 0 2000 1 0 0 0 0 0 0
docker0: 50 1 0 0 0 0 0 0 50 1 0 0 0 0 0 0
vethab12: 70 1 0 0 0 0 0 0 70 1 0 0 0 0 0 0
  ens4: 10 1 0 0 0 0 0 0 20 1 0 0 0 0 0 0
`)
	c, err := Host{Proc: proc, Disk: proc}.Read()
	if err != nil {
		t.Fatal(err)
	}
	if c.CPUBusy != 150 || c.CPUTotal != 1000 || c.CPUs != 2 {
		t.Fatalf("cpu = %d/%d on %d", c.CPUBusy, c.CPUTotal, c.CPUs)
	}
	if c.MemoryUsed != 3000*1024 || c.MemoryTotal != 4000*1024 {
		t.Fatalf("memory = %d/%d", c.MemoryUsed, c.MemoryTotal)
	}
	if c.NetRx != 1010 || c.NetTx != 2020 {
		t.Fatalf("net = %d/%d", c.NetRx, c.NetTx)
	}
	if _, err := (Host{Proc: t.TempDir()}).Read(); err == nil {
		t.Fatal("a missing /proc/stat is an error")
	}
}

type fakeHost struct{ c HostCounters }

func (h *fakeHost) Read() (HostCounters, error) { return h.c, nil }

type fakeDocker struct {
	stats    map[string]docker.Stats
	restarts map[string]int
	labels   map[string]map[string]string
}

func (d *fakeDocker) Stats(_ context.Context, id string) (docker.Stats, error) {
	s, ok := d.stats[id]
	if !ok {
		return s, errors.New("no such container")
	}
	return s, nil
}

func (d *fakeDocker) InspectContainer(_ context.Context, id string) (docker.ContainerDetails, error) {
	out := docker.ContainerDetails{ID: id, RestartCount: d.restarts[id]}
	out.Config.Labels = d.labels[id]
	return out, nil
}

func TestSampler(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 5, 0, time.UTC)
	host := &fakeHost{c: HostCounters{CPUs: 2, MemoryTotal: 8 << 30, MemoryUsed: 2 << 30, DiskUsed: 10, DiskTotal: 100}}
	dk := &fakeDocker{stats: map[string]docker.Stats{"c1": {MemoryUsed: 100 << 20, MemoryLimit: 8 << 30}}, restarts: map[string]int{}}
	serving := map[string]string{"shop-web": "c1"}
	var sent []*agentv1.ReportMetricsRequest
	fail := false
	s := &Sampler{
		Docker: dk, Host: host,
		Workloads: func() map[string]string { return serving },
		Send: func(_ context.Context, req *agentv1.ReportMetricsRequest) error {
			if fail {
				return errors.New("offline")
			}
			sent = append(sent, req)
			return nil
		},
		Now: func() time.Time { return now },
	}
	ctx := context.Background()
	// Each 10s: the host is 25% busy and takes in 1000 B/s; the container
	// uses half a core and sends 500 B/s.
	tick := func() {
		now = now.Add(10 * time.Second)
		host.c.CPUBusy += 250
		host.c.CPUTotal += 1000
		host.c.NetRx += 10_000
		st := dk.stats["c1"]
		st.CPUTotal += 5e9
		st.NetTx += 5000
		dk.stats["c1"] = st
		s.Sample(ctx)
	}
	s.Sample(ctx)
	for range 5 {
		tick()
	}
	if len(sent) != 0 {
		t.Fatal("sent before the minute ended")
	}
	tick() // 10:01:05: the first minute is done
	if len(sent) != 1 || len(sent[0].GetSamples()) != 1 {
		t.Fatalf("sent %v", sent)
	}
	m := sent[0].GetSamples()[0]
	if m.GetTime() != time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("time = %d", m.GetTime())
	}
	n := m.GetNode()
	if math.Abs(n.GetCpuPercent()-25) > 0.01 || n.GetNetRx() != 1000 || n.GetMemoryUsed() != 2<<30 || n.GetDiskTotal() != 100 || n.GetCpus() != 2 {
		t.Fatalf("node = %v", n)
	}
	w := m.GetWorkloads()[0]
	// No limit: Docker reports the host's memory, which means none.
	if w.GetName() != "shop-web" || math.Abs(w.GetCpuPercent()-50) > 0.01 || w.GetNetTx() != 500 || w.GetMemoryLimit() != 0 || w.GetMemoryUsed() != 100<<20 {
		t.Fatalf("workload = %v", w)
	}

	// While slipd is unreachable, minutes wait, up to MaxPending.
	fail = true
	for range 6 * (MaxPending + 5) {
		tick()
	}
	if p := s.Pending(); p != MaxPending {
		t.Fatalf("pending = %d, want %d", p, MaxPending)
	}
	fail = false
	tick()
	if last := sent[len(sent)-1]; len(last.GetSamples()) != MaxPending || s.Pending() != 0 {
		t.Fatalf("sent %d samples, %d left", len(last.GetSamples()), s.Pending())
	}

	// A new container (a deploy) starts its rates afresh; its restarts show.
	serving["shop-web"] = "c2"
	dk.stats["c2"] = docker.Stats{MemoryLimit: 512 << 20}
	dk.restarts["c2"] = 3
	for range 7 {
		tick()
	}
	last := sent[len(sent)-1].GetSamples()
	w = last[len(last)-1].GetWorkloads()[0]
	if w.GetRestarts() != 3 || w.GetMemoryLimit() != 512<<20 {
		t.Fatalf("after the deploy = %v", w)
	}

	// The ceiling every app has is not a limit someone set.
	dk.labels = map[string]map[string]string{"c2": {guard.LabelCeiling: "true"}}
	for range 12 {
		tick()
	}
	last = sent[len(sent)-1].GetSamples()
	if w = last[len(last)-1].GetWorkloads()[0]; w.GetMemoryLimit() != 0 {
		t.Fatalf("the ceiling is reported as a limit: %v", w)
	}
}

func TestSamplerSendsTraffic(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 55, 0, time.UTC)
	meter := &traffic.Meter{Now: func() time.Time { return now }}
	var sent []*agentv1.MetricsSample
	s := &Sampler{Now: func() time.Time { return now }, Traffic: meter.Take,
		Send: func(_ context.Context, req *agentv1.ReportMetricsRequest) error {
			sent = append(sent, req.GetSamples()...)
			return nil
		}}
	ctx := context.Background()
	s.Sample(ctx)
	// Answered while the agent was being replaced, then now.
	meter.Count("web", now.Add(-3*time.Minute), 200, 5, 1)
	meter.Count("web", now, 500, 5, 1)
	now = now.Add(4 * time.Second)
	s.Sample(ctx)
	now = now.Add(4 * time.Second)
	meter.Count("api", now, 200, 5, 1) // the next minute
	s.Sample(ctx)
	if len(sent) != 2 || sent[0].GetTime() != now.Add(-4*time.Minute).Truncate(time.Minute).Unix() || sent[0].GetTraffic()[0].GetCounts().GetOk() != 1 {
		t.Fatalf("sent %v", sent)
	}
	if m := sent[1]; m.GetTime() != now.Add(-time.Minute).Truncate(time.Minute).Unix() || len(m.GetTraffic()) != 1 ||
		m.GetTraffic()[0].GetName() != "web" || m.GetTraffic()[0].GetCounts().GetServerErrors() != 1 {
		t.Fatalf("sent %v", sent)
	}
}
