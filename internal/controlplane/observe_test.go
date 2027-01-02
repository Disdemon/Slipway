package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// inbox is an HTTP transport that keeps every alert sent through it.
type inbox struct {
	mu     sync.Mutex
	got    []delivery
	status int
}

type delivery struct {
	host, path string
	header     http.Header
	body       []byte
}

func (b *inbox) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.got = append(b.got, delivery{host: r.URL.Host, path: r.URL.Path, header: r.Header.Clone(), body: body})
	code := b.status
	if code == 0 {
		code = http.StatusNoContent
	}
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func (b *inbox) take() []delivery {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.got
	b.got = nil
	return out
}

// observeSetup makes a control plane with node n1 and service shop/web on
// it, and an inbox alerts go to.
func observeSetup(t *testing.T, now *time.Time) (*ControlPlane, *inbox) {
	t.Helper()
	cp := newControlPlane(t, func() time.Time { return *now })
	box := &inbox{}
	cp.alertHTTP = &http.Client{Transport: box}
	cp.publicURL = "https://dok.example.com"
	ctx := context.Background()
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: *now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok", "s", *now, state.Node{ID: "n1", Hostname: "box-1", EnrolledAt: *now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "web:1"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	return cp, box
}

func reportWeb(cp *ControlPlane, st agentv1.WorkloadState, now time.Time) {
	cp.reports.set("n1", &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{
		{Name: "shop-web", State: st, Message: "exited with 1"},
	}}, now)
}

func TestReportMetrics(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 30, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	svc := &agentService{cp: cp}
	node := context.WithValue(ctx, nodeIDKey{}, "n1")
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)

	minute := now.Truncate(time.Minute)
	_, err := svc.ReportMetrics(node, &agentv1.ReportMetricsRequest{Samples: []*agentv1.MetricsSample{
		{Time: minute.Add(-3 * time.Hour).Unix(), Node: &agentv1.NodeMetrics{CpuPercent: 99}}, // too old: dropped
		{Time: minute.Unix(), Node: &agentv1.NodeMetrics{CpuPercent: 250, MemoryUsed: 1, MemoryTotal: 2, DiskUsed: 3, DiskTotal: 4},
			Workloads: []*agentv1.WorkloadMetrics{
				{Name: "shop-web", CpuPercent: 40, MemoryUsed: 100, Restarts: 1},
				{Name: "other-node-app", CpuPercent: 1}, // not this node's: dropped
			}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := cp.NodeMetrics(ctx, "n1", "")
	if err != nil || m.Range != "1h" || m.Step != 60 || len(m.Points) != 1 || m.Points[0].CPU != 100 || m.Points[0].DiskTotal != 4 {
		t.Fatalf("node metrics = %+v %v", m, err)
	}
	m, err = cp.ServiceMetrics(ctx, "shop", "", "web", "24h")
	if err != nil || m.Step != 300 || len(m.Points) != 1 || m.Points[0].CPU != 40 || m.Points[0].Restarts != 1 {
		t.Fatalf("service metrics = %+v %v", m, err)
	}
	if recent, _ := cp.store.RecentWorkloadSamples(ctx, minute.Add(-time.Hour)); len(recent) != 1 {
		t.Fatalf("another node's workload was kept: %+v", recent)
	}
	if _, err := cp.ServiceMetrics(ctx, "shop", "", "web", "2y"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad range: %v", err)
	}
	if _, err := svc.ReportMetrics(node, &agentv1.ReportMetricsRequest{Samples: make([]*agentv1.MetricsSample, 121)}); err == nil {
		t.Fatal("too many samples were taken")
	}
}

func TestAlerts(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cp, box := observeSetup(t, &now)
	ctx := context.Background()
	sub := cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)

	if _, err := cp.AddAlertChannel(ctx, ChannelRequest{Kind: state.ChannelDiscord, URL: "https://evil.example.com/api/webhooks/1"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("a Discord channel elsewhere: %v", err)
	}
	disc, err := cp.AddAlertChannel(ctx, ChannelRequest{Kind: state.ChannelDiscord, Name: "dev", URL: "https://discord.com/api/webhooks/1/tok3n"})
	if err != nil || disc.URLHint != "https://discord.com/…" || disc.Secret != "" {
		t.Fatalf("discord = %+v %v", disc, err)
	}
	hook, err := cp.AddAlertChannel(ctx, ChannelRequest{Kind: state.ChannelWebhook, URL: "https://ops.example.com/dokforge"})
	if err != nil || !strings.HasPrefix(hook.Secret, "whsec_") || hook.Name != "webhook" {
		t.Fatalf("webhook = %+v %v", hook, err)
	}
	if list, _ := cp.ListAlertChannels(ctx); len(list) != 2 || list[0].Secret != "" || list[1].Secret != "" {
		t.Fatalf("list shows the secret: %+v", list)
	}

	check := func() {
		t.Helper()
		if err := checkAndSend(cp); err != nil {
			t.Fatal(err)
		}
	}
	firing := func() []string {
		t.Helper()
		list, err := cp.ListAlerts(ctx, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range list {
			out = append(out, a.Rule+" "+a.Subject)
		}
		return out
	}

	// The service stops: it alerts once it has been down for AlertGrace.
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_FAILED, now)
	check()
	if got := firing(); len(got) != 0 || len(box.take()) != 0 {
		t.Fatalf("alerted at once: %v", got)
	}
	now = now.Add(AlertGrace)
	check()
	if got := firing(); len(got) != 1 || got[0] != "service_down shop/web" {
		t.Fatalf("firing = %v", got)
	}
	sent := box.take()
	if len(sent) != 2 {
		t.Fatalf("sent %d", len(sent))
	}
	for _, d := range sent {
		switch d.host {
		case "discord.com":
			var msg struct {
				Embeds []struct{ Title, Description, URL string } `json:"embeds"`
			}
			if err := json.Unmarshal(d.body, &msg); err != nil || len(msg.Embeds) != 1 ||
				msg.Embeds[0].Title != "🔴 Service down: shop/web" || !strings.Contains(msg.Embeds[0].Description, "exited with 1") ||
				msg.Embeds[0].URL != "https://dok.example.com/projects/shop/production/services/web" {
				t.Fatalf("discord body %s", d.body)
			}
		case "ops.example.com":
			ts := d.header.Get("X-Dokforge-Timestamp")
			if d.header.Get("X-Dokforge-Signature") != "v1="+SignWebhook(hook.Secret, ts, d.body) || d.header.Get("X-Dokforge-Event") != "alert.firing" {
				t.Fatalf("webhook headers %v", d.header)
			}
			var ev WebhookEvent
			if err := json.Unmarshal(d.body, &ev); err != nil || ev.Type != "alert.firing" || ev.Alert.Service != "web" || ev.Rule != "Service down" {
				t.Fatalf("webhook body %s", d.body)
			}
		default:
			t.Fatalf("sent to %s", d.host)
		}
	}
	// Still down: nothing new is sent.
	now = now.Add(AlertInterval)
	check()
	if n := len(box.take()); n != 0 {
		t.Fatalf("sent again: %d", n)
	}
	// It runs again: resolved, and both channels hear.
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)
	check()
	sent = box.take()
	if len(firing()) != 0 || len(sent) != 2 || !strings.Contains(string(sent[0].body)+string(sent[1].body), "Resolved") {
		t.Fatalf("resolve: %v, sent %d", firing(), len(sent))
	}

	// Other rules.
	web, _ := cp.store.GetService(ctx, "shop", "", "web")
	if _, err := cp.store.FinishDeploy(ctx, web.ID, 1, state.DeployFailed, "health check timed out", now); err != nil {
		t.Fatal(err)
	}
	minute := now.Truncate(time.Minute)
	var works []state.WorkloadSample
	for i := range 4 {
		works = append(works, state.WorkloadSample{Workload: "shop-web", At: minute.Add(time.Duration(i-3) * time.Minute),
			Restarts: i * 2, MemoryUsed: 95, MemoryLimit: 100})
	}
	if err := cp.store.SaveMetrics(ctx, "n1", []state.NodeSample{{At: minute, DiskUsed: 95, DiskTotal: 100}}, works); err != nil {
		t.Fatal(err)
	}
	check()
	got := strings.Join(firing(), ", ")
	for _, want := range []string{"deploy_failed shop/web", "disk_full server box-1", "restart_loop shop/web", "memory_high shop/web"} {
		if !strings.Contains(got, want) {
			t.Fatalf("firing %q, want %q", got, want)
		}
	}
	box.take()

	// A rule switched off resolves its alert without a message.
	if _, err := cp.SetAlertRule(ctx, RuleDiskFull, AlertRulePatch{Enabled: new(bool)}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetAlertRule(ctx, "made_up", AlertRulePatch{Enabled: new(bool)}); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("unknown rule: %v", err)
	}
	check()
	if got := strings.Join(firing(), ", "); strings.Contains(got, "disk_full") || len(box.take()) != 0 {
		t.Fatalf("after switching off: %q", got)
	}
	rules, _ := cp.ListAlertRules(ctx)
	if len(rules) != len(AlertRules) || rules[4].ID != RuleDiskFull || rules[4].Enabled {
		t.Fatalf("rules = %+v", rules)
	}

	// The node goes away: it alerts after AlertGrace.
	cp.hub.unsubscribe(sub, now)
	check()
	if strings.Contains(strings.Join(firing(), ","), "node_offline") {
		t.Fatal("alerted at once")
	}
	now = now.Add(AlertGrace)
	check()
	if !strings.Contains(strings.Join(firing(), ","), "node_offline server box-1") {
		t.Fatalf("firing = %v", firing())
	}

	// A test message, and a channel that refuses it.
	box.take()
	if err := cp.TestAlertChannel(ctx, hook.ID); err != nil {
		t.Fatal(err)
	}
	if d := box.take(); len(d) != 1 || d[0].header.Get("X-Dokforge-Event") != "alert.test" {
		t.Fatalf("test = %v", d)
	}
	box.status = http.StatusNotFound
	if err := cp.TestAlertChannel(ctx, disc.ID); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "Not Found") {
		t.Fatalf("refused test: %v", err)
	}
	list, _ := cp.ListAlertChannels(ctx)
	for _, c := range list {
		if c.ID == disc.ID && (c.LastError == "" || strings.Contains(c.LastError, "tok3n")) {
			t.Fatalf("last error = %q", c.LastError)
		}
	}
	if err := cp.TestAlertChannel(ctx, "ch_nope"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("unknown channel: %v", err)
	}
}

func TestBytesText(t *testing.T) {
	for n, want := range map[int64]string{512: "512 B", 1536: "1.5 KiB", 3 << 30: "3.0 GiB"} {
		if got := bytesText(n); got != want {
			t.Errorf("bytesText(%d) = %q, want %q", n, got, want)
		}
	}
}

// A rule that cannot be looked at keeps its alerts, and the others go on.
func TestAlertsWithoutOneRule(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := t.Context()
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	away := errors.New("canceling statement due to statement timeout")
	broken := true
	cp.store = brokenStore{cp.store, func(what string) error {
		if broken && (what == "secret stores" || what == "cron alerts") {
			return away
		}
		return nil
	}}
	if _, _, err := cp.store.FireAlert(ctx, state.Alert{Rule: RuleCronFailed, Key: "job", Subject: "shop/web cron nightly", Project: "shop"}, now); err != nil {
		t.Fatal(err)
	}
	firing := func() (out []string) {
		t.Helper()
		list, err := cp.ListAlerts(ctx, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			out = append(out, a.Rule)
		}
		slices.Sort(out)
		return out
	}

	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_FAILED, now)
	for range 2 {
		if err := cp.CheckAlerts(ctx); !errors.Is(err, away) {
			t.Errorf("what went wrong is not told: %v", err)
		}
		now = now.Add(AlertGrace)
	}
	if got := firing(); !slices.Equal(got, []string{RuleCronFailed, RuleServiceDown}) {
		t.Errorf("firing without two of the rules: %v", got)
	}
	broken = false
	if err := cp.CheckAlerts(ctx); err != nil {
		t.Error(err)
	}
	if got := firing(); !slices.Equal(got, []string{RuleServiceDown}) {
		t.Errorf("firing once they are back: %v", got)
	}

	// How long a condition has held is not forgotten either.
	var s alertState
	s.held(now, map[string]bool{}, "uptime_down|check|1", time.Hour)
	s.forgetOthers(map[string]bool{}, map[string]bool{RuleUptimeDown: true})
	if !s.held(now.Add(time.Hour), map[string]bool{}, "uptime_down|check|1", time.Hour) {
		t.Error("a round without the rule starts its wait again")
	}
}
