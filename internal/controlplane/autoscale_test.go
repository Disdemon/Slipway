package controlplane

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestDecide(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 30, 40, 0, time.UTC)
	last := now.Truncate(time.Minute).Add(-time.Minute)
	// Each minute's load, the newest last: of all replicas together.
	minutes := func(replicas int, cpu ...float64) []state.LoadMinute {
		var out []state.LoadMinute
		for i, c := range cpu {
			out = append(out, state.LoadMinute{At: last.Add(-time.Duration(len(cpu)-1-i) * time.Minute), Replicas: replicas, CPU: c})
		}
		return out
	}
	requests := func(ms []state.LoadMinute, n ...int64) []state.LoadMinute {
		for i := range n {
			ms[i].Requests = n[i]
		}
		return ms
	}
	steadily := func(n int, v float64) []float64 { return slices.Repeat([]float64{v}, n) }
	one := func(ms []state.LoadMinute, back, replicas int) []state.LoadMinute {
		ms[len(ms)-1-back].Replicas = replicas
		return ms
	}
	byCPU := state.Autoscale{Min: 1, Max: 10, CPUPercent: 70}
	byBoth := state.Autoscale{Min: 1, Max: 10, CPUPercent: 70, RequestsPerMinute: 100}
	byRequests := state.Autoscale{Min: 1, Max: 10, RequestsPerMinute: 100}
	for _, c := range []struct {
		name    string
		a       state.Autoscale
		serving int
		limit   int64 // thousandths of a core
		minutes []state.LoadMinute
		off     bool // requests are not counted
		to      int
		note    string
		why     string
	}{
		{name: "nothing measured", a: byCPU, serving: 3, to: 3, note: "Not measured"},
		{name: "one busy minute may pass", a: byCPU, serving: 1, minutes: minutes(1, 10, 300), to: 1},
		{name: "only one minute measured", a: byCPU, serving: 1, minutes: minutes(1, 300), to: 1},
		{name: "busy for two", a: byCPU, serving: 1, minutes: minutes(1, 150, 200), to: 3, why: "busy: 200% CPU each"},
		{name: "exactly what is aimed for", a: byCPU, serving: 2, minutes: minutes(2, 140, 140), to: 2},
		{name: "of its own limit", a: byCPU, serving: 2, limit: 500, minutes: minutes(2, 80, 80), to: 3, why: "busy: 80% CPU each"},
		{name: "flat out", a: byCPU, serving: 3, limit: 500, minutes: minutes(3, 150, 149), to: 6},
		{name: "flat out while others start", a: byCPU, serving: 4, limit: 500, minutes: minutes(2, 100, 100), to: 4},
		{name: "no more than allowed", a: state.Autoscale{Min: 1, Max: 3, CPUPercent: 50}, serving: 2, minutes: minutes(2, 400, 400), to: 3, note: "wants 8 replicas, and may have 3"},
		{name: "quiet, but not for long", a: byCPU, serving: 5, minutes: minutes(5, steadily(7, 10)...), to: 5},
		{name: "quiet", a: byCPU, serving: 5, minutes: minutes(5, steadily(10, 100)...), to: 2, why: "quiet: 20% CPU each"},
		{name: "quiet but for one minute", a: byCPU, serving: 5, minutes: minutes(5, append([]float64{240}, steadily(9, 100)...)...), to: 4},
		{name: "one fewer would be too busy", a: byCPU, serving: 3, minutes: minutes(3, steadily(10, 130)...), to: 3},
		{name: "no fewer than allowed", a: state.Autoscale{Min: 2, Max: 9, CPUPercent: 70}, serving: 5, minutes: minutes(5, steadily(10, 1)...), to: 2},
		{name: "one replica not heard from", a: byCPU, serving: 5, minutes: one(minutes(5, steadily(10, 10)...), 0, 4), to: 5},
		{name: "not heard from a while ago", a: byCPU, serving: 5, minutes: one(minutes(5, steadily(10, 10)...), 6, 4), to: 1},
		{name: "requests", a: byRequests, serving: 2, minutes: requests(minutes(2, 1, 1), 450, 500), to: 5, why: "busy: 250 requests a minute each"},
		{name: "the larger of both", a: byBoth, serving: 2, minutes: requests(minutes(2, 300, 300), 450, 500), to: 5, why: "busy: 250 requests"},
		{name: "the larger is CPU", a: byBoth, serving: 2, minutes: requests(minutes(2, 300, 300), 50, 50), to: 5, why: "busy: 150% CPU"},
		{name: "requests not counted: more by CPU", a: byBoth, serving: 2, minutes: minutes(2, 300, 300), off: true, to: 5, note: "only adds"},
		{name: "requests not counted: no fewer", a: byBoth, serving: 5, minutes: minutes(5, steadily(10, 1)...), off: true, to: 5, note: "only adds"},
		{name: "requests not counted, and nothing else", a: byRequests, serving: 5, minutes: minutes(5, steadily(10, 1)...), off: true, to: 5, note: "does not scale"},
	} {
		svc := state.Service{Replicas: c.serving, Autoscale: &c.a, Domains: []state.Domain{{Host: "a.example.com"}}}
		svc.Spec.CPUMillis = c.limit
		d := decide(svc, c.minutes, !c.off, now)
		if d.to != c.to || c.note != "" && !strings.Contains(d.Note, c.note) || c.note == "" && d.Note != "" || c.why != "" && !strings.HasPrefix(d.why, c.why) {
			t.Errorf("%s: to %d (%q, %q), want %d (%q, %q)", c.name, d.to, d.why, d.Note, c.to, c.why, c.note)
		}
	}
	// A minute that just ended may not have all its samples yet.
	early := now.Truncate(time.Minute).Add(5 * time.Second)
	if d := decide(state.Service{Replicas: 1, Autoscale: &byCPU}, minutes(1, 10, 10, 300, 300), true, early); d.to != 1 || *d.CPUPercent != 300 {
		t.Errorf("too early: to %d, %v%%", d.to, *d.CPUPercent)
	}
}

// TestAutoscaleFlow runs a service through a busy and a quiet time: replicas
// are added where there is room, get visitors, and later get none before they
// go.
func TestAutoscaleFlow(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 30, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	store := cp.store
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 2}); err != nil {
		t.Fatal(err)
	}
	servers := []string{"n1", "n2"}
	for i, id := range servers {
		if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: id, EnrolledAt: now.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatal(err)
		}
		cp.hub.subscribe(id, now, true, true, true, true, true, true, true, true, true, true)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "web.example.com"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetAutoscale(ctx, "shop", "", "web", &state.Autoscale{Min: 1, Max: 3}); err != nil {
		t.Fatal(err)
	}
	get := func() ServiceView {
		t.Helper()
		v, err := cp.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	agent := &agentService{cp: cp}
	// minute passes a minute, in which every replica uses cpu, and looks.
	minute := func(cpu float64) {
		t.Helper()
		svc := get()
		for _, id := range servers {
			as := context.WithValue(ctx, nodeIDKey{}, id)
			req := &agentv1.ReportStatusRequest{}
			sample := &agentv1.MetricsSample{Time: now.Truncate(time.Minute).Unix(),
				Node: &agentv1.NodeMetrics{CpuPercent: 30, Cpus: 4, MemoryUsed: 1 << 30, MemoryTotal: 8 << 30}}
			for _, p := range svc.Placements() {
				if p.NodeID == id {
					w := svc.AsReplica(p.Ordinal, id).Workload()
					req.Workloads = append(req.Workloads, &agentv1.WorkloadStatus{Name: w.Name, State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING,
						SpecHash: w.Hash(), Address: "10.240.0." + string(rune('0'+p.Ordinal))})
					sample.Workloads = append(sample.Workloads, &agentv1.WorkloadMetrics{Name: w.Name, CpuPercent: cpu, MemoryUsed: 1 << 28})
				}
			}
			if _, err := agent.ReportStatus(as, req); err != nil {
				t.Fatal(err)
			}
			if _, err := agent.ReportMetrics(as, &agentv1.ReportMetricsRequest{Samples: []*agentv1.MetricsSample{sample}}); err != nil {
				t.Fatal(err)
			}
		}
		now = now.Add(time.Minute)
		cp.sweepAutoscale(ctx)
	}
	// visited is which replicas the proxies of both servers send visitors to.
	visited := func(node string) (local, remote []string) {
		t.Helper()
		n, services, err := store.NodeServices(ctx, node)
		if err != nil {
			t.Fatal(err)
		}
		doc := desiredState(n, services, nil, nil, "")
		cp.replicaState(doc, services)
		drainRoutes(doc, services)
		if len(doc.Routes) == 0 {
			return nil, nil
		}
		r := doc.Routes[0]
		return append([]string{r.GetWorkload()}, r.GetLocalWorkloads()...), r.GetRemoteUpstreams()
	}

	minute(200) // its deploy ends here
	if v := get(); v.Deploy.Status != state.DeploySucceeded || v.Replicas != 1 || v.AutoscaleStatus == nil {
		t.Fatalf("%s, %d replicas, %+v", v.Deploy.Status, v.Replicas, v.AutoscaleStatus)
	}
	minute(200)
	if v := get(); v.Replicas != 1 {
		t.Fatalf("%d replicas after one busy minute", v.Replicas)
	}
	minute(200)
	v := get()
	if v.Replicas != 3 || v.AutoscaleStatus.Replicas != 3 {
		t.Fatalf("%d replicas after two, %+v", v.Replicas, v.AutoscaleStatus)
	}
	at := v.Placements()
	if at[1].NodeID == at[0].NodeID || at[2].NodeID == "" {
		t.Fatalf("placed %+v", at)
	}
	// What was measured before the new ones came says nothing about now.
	minute(60)
	minute(60)
	if v = get(); v.Replicas != 3 || v.AutoscaleStatus.CPUPercent == nil || *v.AutoscaleStatus.CPUPercent != 60 {
		t.Fatalf("%d replicas, %+v", v.Replicas, v.AutoscaleStatus)
	}
	local, remote := visited(at[1].NodeID)
	if len(local)+len(remote) != 3 {
		t.Fatalf("visitors go to %v and %v", local, remote)
	}

	for range 11 {
		if minute(5); get().Serving() < 3 {
			break
		}
	}
	if v = get(); v.Replicas != 3 || v.Serving() != 1 || !v.ReplicaStatus[2].Leaving || v.ReplicaStatus[0].Leaving {
		t.Fatalf("%d of %d serve, %+v", v.Serving(), v.Replicas, v.ReplicaStatus)
	}
	// They run on, and nobody is sent there: the server without the one that
	// stays passes its visitors on.
	for _, id := range servers {
		local, remote := visited(id)
		if !slices.Equal(local, []string{"shop-web"}) || id != at[0].NodeID && !slices.Equal(remote, []string{"10.240.0.1:80"}) ||
			id == at[0].NodeID && len(remote) > 0 {
			t.Errorf("%s sends visitors to %v and %v", id, local, remote)
		}
	}
	now = now.Add(drainTime)
	cp.sweepAutoscale(ctx)
	if v = get(); v.Replicas != 1 || len(v.ReplicaStatus) != 0 {
		t.Fatalf("%d replicas are left", v.Replicas)
	}
	entries, err := cp.Audit(ctx, state.AuditFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.Action == "service.autoscale" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d changes in the audit log, want 2", n)
	}
	// A deploy going on is not disturbed.
	if _, err := cp.Redeploy(ctx, "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	cp.sweepAutoscale(ctx)
	if st := get().AutoscaleStatus; !strings.Contains(st.Note, "deploy") {
		t.Errorf("%+v", st)
	}
}

// TestAutoscaleFromFiles: a dokforge.toml turns automatic scaling on and off,
// and what a file does not say stays as it was.
func TestAutoscaleFromFiles(t *testing.T) {
	cp := newControlPlane(t, nil)
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	put := func(stack, kind, content string) state.Service {
		t.Helper()
		if _, err := cp.PutStack(ctx, "shop", "", stack, StackRequest{Kind: kind, Content: content}); err != nil {
			t.Fatal(err)
		}
		v, err := cp.GetService(ctx, "shop", "", stack)
		if err != nil {
			t.Fatal(err)
		}
		return v.Service
	}
	toml := func(line string) state.Service {
		t.Helper()
		return put("web", state.StackDokForge, "project = \"shop\"\n[services.web]\nimage = \"nginx\"\n"+line+"\n")
	}
	if svc := toml("autoscale = { min = 2, max = 5 }"); svc.Autoscale == nil || svc.Autoscale.CPUPercent != 70 || svc.Replicas != 2 {
		t.Errorf("on: %+v, %d replicas", svc.Autoscale, svc.Replicas)
	}
	if svc := toml(""); svc.Autoscale == nil {
		t.Error("a file that says nothing turned it off")
	}
	if svc := toml("autoscale = { min = 3, max = 5, requests = 90 }"); svc.Replicas != 3 || svc.Autoscale.CPUPercent != 0 {
		t.Errorf("changed: %+v, %d replicas", svc.Autoscale, svc.Replicas)
	}
	if svc := toml("replicas = 1"); svc.Autoscale != nil || svc.Replicas != 1 {
		t.Errorf("a fixed number: %+v, %d replicas", svc.Autoscale, svc.Replicas)
	}
	// Compose has no word for it, so its number is not a wish to stop.
	const file = "services:\n  api:\n    image: nginx\n    deploy:\n      replicas: 2\n"
	put("api", state.StackCompose, file)
	if _, err := cp.SetAutoscale(ctx, "shop", "", "api", &state.Autoscale{Min: 3, Max: 6}); err != nil {
		t.Fatal(err)
	}
	if svc := put("api", state.StackCompose, file); svc.Autoscale == nil || svc.Replicas != 3 {
		t.Errorf("the Compose file again: %+v, %d replicas", svc.Autoscale, svc.Replicas)
	}
}
