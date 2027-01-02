package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// botAPI is a stand-in for Telegram's Bot API that keeps what it is sent.
type botAPI struct {
	mu   sync.Mutex
	got  []botMessage
	fail string // when set, the description of a refusal
}

type botMessage struct {
	Path        string
	ChatID      string `json:"chat_id"`
	Text        string `json:"text"`
	ParseMode   string `json:"parse_mode"`
	LinkPreview struct {
		Disabled bool `json:"is_disabled"`
	} `json:"link_preview_options"`
}

func (b *botAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := botMessage{Path: r.URL.Path}
	_ = json.NewDecoder(r.Body).Decode(&m)
	b.got = append(b.got, m)
	if b.fail != "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 400, "description": b.fail})
		return
	}
	_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
}

func (b *botAPI) take() []botMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.got
	b.got = nil
	return out
}

func TestTelegramChannel(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	bot := &botAPI{}
	srv := httptest.NewServer(bot)
	defer srv.Close()
	// Never the real Bot API.
	cp.telegramAPI, cp.alertHTTP = srv.URL, nil

	const token = "123456789:AAexample_token-0123456789"
	for _, req := range []ChannelRequest{
		{Kind: state.ChannelTelegram, ChatID: "-100123"},
		{Kind: state.ChannelTelegram, BotToken: token},
		{Kind: state.ChannelTelegram, BotToken: "123:../../getMe", ChatID: "-100123"},
		{Kind: state.ChannelTelegram, BotToken: token, ChatID: "not a chat"},
		{Kind: state.ChannelTelegram, BotToken: token, ChatID: "1", URL: "https://example.com"},
		{Kind: state.ChannelWebhook, URL: "https://example.com", BotToken: token},
	} {
		if _, err := cp.AddAlertChannel(ctx, req); !errors.Is(err, ErrInvalidArgument) || strings.Contains(err.Error(), token) {
			t.Fatalf("%+v: %v", req, err)
		}
	}

	added, err := cp.AddAlertChannel(ctx, ChannelRequest{Kind: state.ChannelTelegram, BotToken: token, ChatID: "-100123"})
	if err != nil || added.ChatID != "-100123" || added.Name != "telegram" || added.Secret != "" || added.URLHint != "" {
		t.Fatalf("added = %+v %v", added, err)
	}
	list, err := cp.ListAlertChannels(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v %v", list, err)
	}
	if shown, _ := json.Marshal(list); strings.Contains(string(shown), "AAexample") {
		t.Fatalf("the list shows the token: %s", shown)
	}

	if err := cp.TestAlertChannel(ctx, added.ID); err != nil {
		t.Fatal(err)
	}
	sent := bot.take()
	if len(sent) != 1 || sent[0].Path != "/bot"+token+"/sendMessage" || sent[0].ChatID != "-100123" || sent[0].ParseMode != "HTML" ||
		!sent[0].LinkPreview.Disabled || !strings.Contains(sent[0].Text, "<b>DokForge alerts work</b>") ||
		!strings.Contains(sent[0].Text, `<a href="https://dok.example.com">Open in DokForge</a>`) {
		t.Fatalf("test message = %+v", sent)
	}

	// An alert's text cannot make markup or mention anyone.
	cp.sendAlert(ctx, state.Alert{Rule: RuleServiceDown, Subject: "shop/web", Project: "shop", Service: "web", Firing: true,
		StartedAt: now, Message: `exited: <a href="x">@everyone</a> & more`})
	sent = bot.take()
	if len(sent) != 1 {
		t.Fatalf("sent = %+v", sent)
	}
	text := sent[0].Text
	for _, want := range []string{"<b>🔴 Service down: shop/web</b>", "&lt;a href=&#34;x&#34;&gt;@⁠everyone&lt;/a&gt; &amp; more",
		`<a href="https://dok.example.com/projects/shop/production/services/web">Open in DokForge</a>`} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %q", want, text)
		}
	}

	// Rules per channel work as for any other.
	if _, err := cp.SetAlertChannelRules(ctx, added.ID, []string{RuleDiskFull}); err != nil {
		t.Fatal(err)
	}
	cp.sendAlert(ctx, state.Alert{Rule: RuleServiceDown, Subject: "shop/web", Firing: true, StartedAt: now})
	if sent := bot.take(); len(sent) != 0 {
		t.Fatalf("sent a rule it does not get: %+v", sent)
	}

	// A refusal says why, and never the token.
	bot.fail = "Bad Request: chat not found " + token
	err = cp.TestAlertChannel(ctx, added.ID)
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "chat not found") || strings.Contains(err.Error(), "AAexample") {
		t.Fatalf("refused = %v", err)
	}
	// Nor does a server that cannot be reached.
	srv.Close()
	err = cp.TestAlertChannel(ctx, added.ID)
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "AAexample") {
		t.Fatalf("unreachable = %v", err)
	}
	list, _ = cp.ListAlertChannels(ctx)
	if list[0].LastError == "" || strings.Contains(list[0].LastError, "AAexample") {
		t.Fatalf("last error = %q", list[0].LastError)
	}
}

func patchOf(t *testing.T, body string) AlertRulePatch {
	t.Helper()
	var p AlertRulePatch
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func ruleByID(t *testing.T, rules []AlertRule, id string) AlertRule {
	t.Helper()
	i := slices.IndexFunc(rules, func(r AlertRule) bool { return r.ID == id })
	if i < 0 {
		t.Fatalf("no rule %s", id)
	}
	return rules[i]
}

func TestAlertRuleSettings(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()

	for _, r := range AlertRules {
		if r.Description == "" || !r.Enabled || r.EnabledFrom != FromDefault {
			t.Errorf("default rule %+v", r)
		}
	}
	disk := ruleByID(t, AlertRules, RuleDiskFull)
	if disk.number() != 90 || disk.wait() != 0 || disk.Scope != ScopeServer || disk.ThresholdFrom != FromDefault {
		t.Fatalf("disk = %+v", disk)
	}

	for _, c := range []struct{ project, rule, body string }{
		{"", RuleDiskFull, `{}`},
		{"", RuleDiskFull, `{"threshold":100}`},
		{"", RuleDiskFull, `{"threshold":0}`},
		{"", RuleDeployFailed, `{"threshold":3}`},
		{"", RuleDeployFailed, `{"for_seconds":60}`},
		{"", RuleRestartLoop, `{"for_seconds":30}`},
		{"", RuleMemoryHigh, `{"for_seconds":-1}`},
		{"", RuleMemoryHigh, `{"for_seconds":90000}`},
		{"shop", RuleDiskFull, `{"threshold":50}`},
		{"shop", RuleNodeOffline, `{"enabled":false}`},
	} {
		var err error
		if c.project == "" {
			_, err = cp.SetAlertRule(ctx, c.rule, patchOf(t, c.body))
		} else {
			_, err = cp.SetProjectAlertRule(ctx, c.project, c.rule, patchOf(t, c.body))
		}
		if !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s %s %s: %v", c.project, c.rule, c.body, err)
		}
	}
	if _, err := cp.SetProjectAlertRule(ctx, "nope", RuleMemoryHigh, patchOf(t, `{"threshold":80}`)); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("unknown project: %v", err)
	}
	if _, err := cp.ProjectAlertRules(ctx, "nope"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("unknown project's rules: %v", err)
	}

	// For everyone, then for one project on top.
	r, err := cp.SetAlertRule(ctx, RuleMemoryHigh, patchOf(t, `{"threshold":80,"for_seconds":120}`))
	if err != nil || r.number() != 80 || r.wait() != 2*time.Minute || r.ThresholdFrom != FromGlobal || !r.Enabled ||
		r.Description != "A service uses more than 80% of its memory limit for 2 minutes." {
		t.Fatalf("global = %+v %v", r, err)
	}
	r, err = cp.SetProjectAlertRule(ctx, "shop", RuleMemoryHigh, patchOf(t, `{"threshold":70}`))
	if err != nil || r.number() != 70 || r.ThresholdFrom != FromProject || r.wait() != 2*time.Minute || r.ForFrom != FromGlobal {
		t.Fatalf("project = %+v %v", r, err)
	}
	// A field left out stays; null inherits again.
	r, err = cp.SetProjectAlertRule(ctx, "shop", RuleMemoryHigh, patchOf(t, `{"for_seconds":0}`))
	if err != nil || r.number() != 70 || r.wait() != 0 || r.ForFrom != FromProject {
		t.Fatalf("project for = %+v %v", r, err)
	}
	r, err = cp.SetProjectAlertRule(ctx, "shop", RuleMemoryHigh, patchOf(t, `{"threshold":null}`))
	if err != nil || r.number() != 80 || r.ThresholdFrom != FromGlobal || r.wait() != 0 {
		t.Fatalf("project inherit = %+v %v", r, err)
	}
	// The other project's rules are untouched.
	mine, err := cp.ProjectAlertRules(ctx, "shop")
	if err != nil || ruleByID(t, mine, RuleMemoryHigh).wait() != 0 {
		t.Fatalf("shop = %v %v", mine, err)
	}
	for _, r := range mine {
		if r.Scope != ScopeProject {
			t.Errorf("a project lists %s", r.ID)
		}
	}
	others, err := cp.ProjectAlertRules(ctx, "default")
	if err != nil || ruleByID(t, others, RuleMemoryHigh).wait() != 2*time.Minute {
		t.Fatalf("default = %v %v", others, err)
	}
	r, err = cp.ResetProjectAlertRule(ctx, "shop", RuleMemoryHigh)
	if err != nil || r.wait() != 2*time.Minute || r.ForFrom != FromGlobal {
		t.Fatalf("reset project = %+v %v", r, err)
	}

	// Off for a project only, and a project cannot switch on what is off
	// for everyone.
	r, err = cp.SetProjectAlertRule(ctx, "shop", RuleDeployFailed, patchOf(t, `{"enabled":false}`))
	if err != nil || r.Enabled || r.EnabledFrom != FromProject {
		t.Fatalf("off for shop = %+v %v", r, err)
	}
	if _, err := cp.SetAlertRule(ctx, RuleDeployFailed, patchOf(t, `{"enabled":false}`)); err != nil {
		t.Fatal(err)
	}
	r, err = cp.SetProjectAlertRule(ctx, "shop", RuleDeployFailed, patchOf(t, `{"enabled":true}`))
	if err != nil || r.Enabled || r.EnabledFrom != FromGlobal {
		t.Fatalf("on for shop = %+v %v", r, err)
	}

	r, err = cp.ResetAlertRule(ctx, RuleMemoryHigh)
	if err != nil || r.number() != 90 || r.ThresholdFrom != FromDefault {
		t.Fatalf("reset = %+v %v", r, err)
	}
	all, err := cp.ListAlertRules(ctx)
	if err != nil || ruleByID(t, all, RuleMemoryHigh).number() != 90 || ruleByID(t, all, RuleDeployFailed).Enabled {
		t.Fatalf("all = %v %v", all, err)
	}
}

// A server that has not reported since dokd started says nothing about its
// services, so what fires about them stays.
func TestServiceDownUntilHeard(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	cp, box := observeSetup(t, &now)
	ctx := context.Background()
	cp.store.CreateAlertChannel(ctx, state.AlertChannel{Kind: state.ChannelWebhook, Name: "ops", URL: "https://ops.example.com/x"}, now)
	// Maintenance mode needs a domain to show its page on.
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "web:1"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "shop.example.com"}}}); err != nil {
		t.Fatal(err)
	}
	down := func() bool {
		t.Helper()
		if err := checkAndSend(cp); err != nil {
			t.Fatal(err)
		}
		list, err := cp.ListAlerts(ctx, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list, func(a state.Alert) bool { return a.Rule == RuleServiceDown })
	}
	sub := cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_FAILED, now)
	down()
	now = now.Add(AlertGrace)
	if !down() {
		t.Fatal("not firing")
	}
	box.take()

	// dokd restarts: the server is not connected, then not yet reporting.
	cp.hub.unsubscribe(sub, now)
	cp.reports.forget("n1")
	cp.alerts.seen = nil
	if !down() {
		t.Fatal("resolved while the server was away")
	}
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	if !down() {
		t.Fatal("resolved before the server reported")
	}
	if sent := box.take(); len(sent) != 0 {
		t.Fatalf("sent %d messages", len(sent))
	}
	// Maintenance mode is expected downtime, heard from or not: the alert
	// ends without a message.
	cp.reports.forget("n1")
	maintain := func(on bool) {
		t.Helper()
		if _, err := cp.SetMaintenance(ctx, "shop", "", "web", state.MaintenanceChange{Enabled: on}); err != nil {
			t.Fatal(err)
		}
	}
	maintain(true)
	if down() {
		t.Fatal("still firing in maintenance mode")
	}
	if sent := box.take(); len(sent) != 0 {
		t.Fatalf("sent %d messages for maintenance", len(sent))
	}
	maintain(false)
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_FAILED, now)
	down()
	now = now.Add(AlertGrace)
	if !down() {
		t.Fatal("not firing again after maintenance")
	}
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)
	if down() {
		t.Fatal("still firing once it runs")
	}
}

func TestTelegramCut(t *testing.T) {
	out := telegramEscape(strings.Repeat("@", 3000), 3000)
	if n := len([]rune(out)); n != 3000 {
		t.Fatalf("%d characters", n)
	}
}

// The checks use the values in effect for each service's project.
func TestAlertThresholds(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	cp, box := observeSetup(t, &now)
	ctx := context.Background()
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "api", Image: "api:1", CPUMillis: 500}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)

	// sample records a minute of use: memory and CPU as shares of a limit of
	// 100 bytes and of one core, and the restarts counted so far.
	sample := func(memory int64, webCPU, apiCPU float64, restarts int, disk int64) {
		t.Helper()
		at := now.Truncate(time.Minute)
		err := cp.store.SaveMetrics(ctx, "n1", []state.NodeSample{{At: at, CPUs: 2, DiskUsed: disk, DiskTotal: 100}},
			[]state.WorkloadSample{
				{Workload: "shop-web", At: at, MemoryUsed: memory, MemoryLimit: 100, CPU: webCPU, Restarts: restarts},
				{Workload: "shop-api", At: at, CPU: apiCPU},
			})
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func() string {
		t.Helper()
		if err := checkAndSend(cp); err != nil {
			t.Fatal(err)
		}
		list, err := cp.ListAlerts(ctx, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range list {
			out = append(out, a.Rule+" "+a.Subject)
		}
		slices.Sort(out)
		return strings.Join(out, ", ")
	}
	set := func(rule, body string) {
		t.Helper()
		if _, err := cp.SetAlertRule(ctx, rule, patchOf(t, body)); err != nil {
			t.Fatal(err)
		}
	}
	setShop := func(rule, body string) {
		t.Helper()
		if _, err := cp.SetProjectAlertRule(ctx, "shop", rule, patchOf(t, body)); err != nil {
			t.Fatal(err)
		}
	}

	// 85% of memory and of the disk is under the built-in 90%, and one core
	// of two is half for a service with no limit. api uses 48% of its CPU
	// limit of half a core.
	sample(85, 100, 24, 0, 85)
	if got := check(); got != "" {
		t.Fatalf("firing %q", got)
	}
	// The project asks for less memory, everyone for less disk.
	setShop(RuleMemoryHigh, `{"threshold":80}`)
	set(RuleDiskFull, `{"threshold":80}`)
	if got := check(); got != "disk_full server box-1, memory_high shop/web" {
		t.Fatalf("lower thresholds: %q", got)
	}
	// Raised again: they resolve.
	setShop(RuleMemoryHigh, `{"threshold":null}`)
	set(RuleDiskFull, `{"threshold":null}`)
	if got := check(); got != "" {
		t.Fatalf("raised: %q", got)
	}

	// CPU: web has no limit, so its share is of the server's two CPUs; api's
	// is of its half core. Both must stay there for the rule's duration.
	now = now.Add(time.Minute)
	sample(10, 190, 48, 0, 10)
	box.take()
	if got := check(); got != "" {
		t.Fatalf("CPU alerted at once: %q", got)
	}
	now = now.Add(CPUHighFor)
	sample(10, 190, 48, 0, 10)
	if got := check(); got != "cpu_high shop/api, cpu_high shop/web" {
		t.Fatalf("CPU: %q", got)
	}
	// A restart of dokd forgets how long it has held; what fires stays.
	cp.alerts.seen = nil
	if got := check(); got != "cpu_high shop/api, cpu_high shop/web" {
		t.Fatalf("after a restart: %q", got)
	}
	// Just under the threshold it keeps firing; clearly under, it resolves.
	now = now.Add(time.Minute)
	sample(10, 174, 44, 0, 10) // 87% and 88%
	if got := check(); got != "cpu_high shop/api, cpu_high shop/web" {
		t.Fatalf("just under the threshold: %q", got)
	}
	now = now.Add(time.Minute)
	sample(10, 160, 48, 0, 10) // 80% and 96%
	if got := check(); got != "cpu_high shop/api" {
		t.Fatalf("clearly under it: %q", got)
	}
	// Switched off for the project, it resolves without a message.
	box.take()
	cp.store.CreateAlertChannel(ctx, state.AlertChannel{Kind: state.ChannelWebhook, Name: "ops", URL: "https://ops.example.com/x"}, now)
	setShop(RuleCPUHigh, `{"enabled":false}`)
	if got := check(); got != "" || len(box.take()) != 0 {
		t.Fatalf("switched off for shop: %q", got)
	}

	// A duration on a rule that otherwise fires at once.
	setShop(RuleMemoryHigh, `{"for_seconds":300}`)
	now = now.Add(time.Minute)
	sample(95, 0, 0, 0, 10)
	if got := check(); got != "" {
		t.Fatalf("memory alerted at once: %q", got)
	}
	now = now.Add(5 * time.Minute)
	sample(95, 0, 0, 0, 10)
	if got := check(); got != "memory_high shop/web" {
		t.Fatalf("memory after 5 minutes: %q", got)
	}

	// Restarts: 2 in the window are under 3, but not under the project's 2;
	// a shorter window forgets them.
	setShop(RuleMemoryHigh, `{"enabled":false}`)
	now = now.Add(10 * time.Minute)
	sample(10, 0, 0, 0, 10)
	now = now.Add(4 * time.Minute)
	sample(10, 0, 0, 2, 10)
	if got := check(); got != "" {
		t.Fatalf("two restarts: %q", got)
	}
	setShop(RuleRestartLoop, `{"threshold":2}`)
	if got := check(); got != "restart_loop shop/web" {
		t.Fatalf("two restarts against 2: %q", got)
	}
	setShop(RuleRestartLoop, `{"for_seconds":180}`)
	if got := check(); got != "" {
		t.Fatalf("outside a 3 minute window: %q", got)
	}
	// The window is bounded, whoever asks.
	if _, err := cp.SetProjectAlertRule(ctx, "shop", RuleRestartLoop, patchOf(t, `{"for_seconds":3601}`)); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("a window over an hour: %v", err)
	}
}
