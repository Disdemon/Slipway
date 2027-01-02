package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) ServiceUsage(_ context.Context, project, env, name string) (controlplane.ServiceUsage, error) {
	if name != "web" {
		return controlplane.ServiceUsage{}, state.ErrNotFound
	}
	return controlplane.ServiceUsage{Days: 7, MemoryPeak: 300 << 20, SuggestedMemory: 512 << 20}, nil
}

func (f *fakeControlPlane) ServiceMetrics(_ context.Context, project, env, name, rng string) (controlplane.Metrics, error) {
	if rng == "2y" {
		return controlplane.Metrics{}, fmt.Errorf("%w: range is one of 1h, 6h, 24h and 7d", controlplane.ErrInvalidArgument)
	}
	f.metricsOf = project + "/" + env + "/" + name + "@" + rng
	return controlplane.Metrics{Range: "1h", Step: 60, Points: []state.MetricPoint{{At: time.Unix(0, 0).UTC(), CPU: 12.5}}}, nil
}

func (f *fakeControlPlane) NodeMetrics(_ context.Context, nodeID, rng string) (controlplane.Metrics, error) {
	if nodeID != "n1" {
		return controlplane.Metrics{}, fmt.Errorf("%w: no node", state.ErrNotFound)
	}
	return controlplane.Metrics{Range: rng, Points: []state.MetricPoint{}}, nil
}

func (f *fakeControlPlane) ListAlerts(_ context.Context, firingOnly bool, projects []string) ([]state.Alert, error) {
	f.firingOnly, f.alertsOf = firingOnly, projects
	return []state.Alert{{ID: 1, Rule: "service_down", Key: "svc_secret_key", Subject: "shop/web", Firing: true}}, nil
}

func (f *fakeControlPlane) ListAlertRules(context.Context) ([]controlplane.AlertRule, error) {
	return controlplane.AlertRules, nil
}

// rulePatch writes a change to a rule as the fake keeps it.
func rulePatch(p controlplane.AlertRulePatch) string {
	var parts []string
	if p.Enabled != nil {
		parts = append(parts, fmt.Sprintf("enabled=%v", *p.Enabled))
	}
	for _, f := range []struct {
		name string
		v    controlplane.Optional[int]
	}{{"threshold", p.Threshold}, {"for", p.ForSeconds}} {
		if !f.v.Set {
			continue
		}
		if f.v.Value == nil {
			parts = append(parts, f.name+"=null")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%d", f.name, *f.v.Value))
	}
	return strings.Join(parts, " ")
}

func (f *fakeControlPlane) SetAlertRule(_ context.Context, id string, p controlplane.AlertRulePatch) (controlplane.AlertRule, error) {
	f.ruleSet = id + " " + rulePatch(p)
	return controlplane.AlertRule{ID: id}, nil
}

func (f *fakeControlPlane) ResetAlertRule(_ context.Context, id string) (controlplane.AlertRule, error) {
	f.ruleSet = "reset " + id
	return controlplane.AlertRule{ID: id}, nil
}

func (f *fakeControlPlane) ProjectAlertRules(context.Context, string) ([]controlplane.AlertRule, error) {
	return controlplane.AlertRules, nil
}

func (f *fakeControlPlane) SetProjectAlertRule(_ context.Context, project, id string, p controlplane.AlertRulePatch) (controlplane.AlertRule, error) {
	f.ruleSet = project + "/" + id + " " + rulePatch(p)
	return controlplane.AlertRule{ID: id}, nil
}

func (f *fakeControlPlane) ResetProjectAlertRule(_ context.Context, project, id string) (controlplane.AlertRule, error) {
	f.ruleSet = "reset " + project + "/" + id
	return controlplane.AlertRule{ID: id}, nil
}

func (f *fakeControlPlane) ListAlertChannels(context.Context) ([]controlplane.ChannelView, error) {
	return []controlplane.ChannelView{{AlertChannel: state.AlertChannel{ID: "ch_1", Kind: state.ChannelDiscord, URL: "https://discord.com/api/webhooks/1/tok3n"}, URLHint: "https://discord.com/…"}}, nil
}

func (f *fakeControlPlane) AddAlertChannel(_ context.Context, req controlplane.ChannelRequest) (controlplane.ChannelView, error) {
	f.channelAdded = req
	return controlplane.ChannelView{AlertChannel: state.AlertChannel{ID: "ch_2", Kind: req.Kind}, Secret: "whsec_x"}, nil
}

func (f *fakeControlPlane) DeleteAlertChannel(_ context.Context, id string) error {
	if id != "ch_1" {
		return fmt.Errorf("%w: no channel", state.ErrNotFound)
	}
	return nil
}

func (f *fakeControlPlane) TestAlertChannel(_ context.Context, id string) error {
	if id == "ch_down" {
		return fmt.Errorf("%w: the test did not arrive: the channel answered 404 Not Found", controlplane.ErrUnavailable)
	}
	return nil
}

func TestObserveRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/metrics?environment=staging&range=24h", "")
	if rec.Code != http.StatusOK || f.metricsOf != "shop/staging/web@24h" || !strings.Contains(rec.Body.String(), `"cpu":12.5`) {
		t.Fatalf("service metrics: %d %s %q", rec.Code, rec.Body, f.metricsOf)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/metrics?range=2y", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad range: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/nodes/n9/metrics", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown node: %d", rec.Code)
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/alerts?firing=1", "")
	if rec.Code != http.StatusOK || !f.firingOnly || !strings.Contains(rec.Body.String(), `"subject":"shop/web"`) || strings.Contains(rec.Body.String(), "svc_secret_key") {
		t.Fatalf("alerts: %d %s", rec.Code, rec.Body)
	}
	for cookie, want := range map[string][]string{"c-dev": nil, "c-shopdev": {"shop"}} {
		browser(t, NewHandler(f, Options{Auth: teamAuth()}), http.MethodGet, "/api/v1/alerts", "", cookie, true)
		if !slices.Equal(f.alertsOf, want) || (f.alertsOf == nil) != (want == nil) {
			t.Errorf("%s gets the alerts of %q, want %q", cookie, f.alertsOf, want)
		}
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/alert-rules", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"restart_loop"`) {
		t.Fatalf("rules: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/alert-rules/disk_full", `{"enabled":false}`); rec.Code != http.StatusOK || f.ruleSet != "disk_full enabled=false" {
		t.Fatalf("set rule: %d %s", rec.Code, rec.Body)
	}
	// A field left out keeps its value; null goes back to the inherited one.
	for _, c := range []struct{ method, path, body, want string }{
		{http.MethodPut, "/api/v1/alert-rules/disk_full", `{"threshold":80,"for_seconds":null}`, "disk_full threshold=80 for=null"},
		{http.MethodDelete, "/api/v1/alert-rules/disk_full", "", "reset disk_full"},
		{http.MethodPut, "/api/v1/projects/shop/alert-rules/memory_high", `{"for_seconds":300}`, "shop/memory_high for=300"},
		{http.MethodDelete, "/api/v1/projects/shop/alert-rules/memory_high", "", "reset shop/memory_high"},
	} {
		if rec := serve(t, f, c.method, c.path, c.body); rec.Code != http.StatusOK || f.ruleSet != c.want {
			t.Fatalf("%s %s: %d %s %q", c.method, c.path, rec.Code, rec.Body, f.ruleSet)
		}
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/alert-rules/disk_full", `{"treshold":80}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a misspelt field: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/alert-rules", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"threshold_from":"default"`) {
		t.Fatalf("project rules: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodGet, "/api/v1/alert-channels", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "tok3n") || !strings.Contains(rec.Body.String(), `"url":"https://discord.com/…"`) {
		t.Fatalf("channels show the URL's token: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/alert-channels", `{"kind":"webhook","name":"ops","url":"https://ops.example.com/x"}`)
	if rec.Code != http.StatusCreated || f.channelAdded.URL != "https://ops.example.com/x" || !strings.Contains(rec.Body.String(), `"secret":"whsec_x"`) {
		t.Fatalf("add channel: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/alert-channels/ch_1", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/alert-channels/ch_1/test", ""); rec.Code != http.StatusOK {
		t.Fatalf("test: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/alert-channels/ch_down/test", ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "404") {
		t.Fatalf("failed test: %d %s", rec.Code, rec.Body)
	}
	// Logs: follow and search reach the control plane.
	rec = serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/logs?q=error&since=2026-12-11T10:00:00.5Z&search_lines=9000", "")
	if rec.Code != http.StatusOK || f.logQuery.Search != "error" || f.logQuery.SearchLines != 9000 ||
		!f.logQuery.Since.Equal(time.Date(2026, 12, 11, 10, 0, 0, 500_000_000, time.UTC)) {
		t.Fatalf("logs query: %d %+v", rec.Code, f.logQuery)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/logs?since=yesterday", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad since: %d", rec.Code)
	}
}

func (f *fakeControlPlane) SetAlertChannelRules(_ context.Context, id string, rules []string) (controlplane.ChannelView, error) {
	f.channelRules = rules
	return controlplane.ChannelView{AlertChannel: state.AlertChannel{ID: id, Rules: rules}}, nil
}

func (f *fakeControlPlane) SMTP(context.Context) (controlplane.SMTPView, error) {
	if f.smtpSet.Host == "" {
		return controlplane.SMTPView{}, nil
	}
	m := f.smtpSet
	return controlplane.SMTPView{Configured: true, SMTPSettings: &m, PasswordSet: m.Password != ""}, nil
}

func (f *fakeControlPlane) SetSMTP(ctx context.Context, m state.SMTPSettings) (controlplane.SMTPView, error) {
	if m.Host == "bad" {
		return controlplane.SMTPView{}, fmt.Errorf("%w: could not reach bad:587", controlplane.ErrInvalidArgument)
	}
	f.smtpSet = m
	return f.SMTP(ctx)
}

func (f *fakeControlPlane) DeleteSMTP(context.Context) error {
	f.smtpSet = state.SMTPSettings{}
	return nil
}

func (f *fakeControlPlane) TestSMTP(_ context.Context, to string) error {
	f.smtpTestTo = to
	return nil
}

func TestSMTPAndChannelRuleRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodGet, "/api/v1/smtp", ""); rec.Code != http.StatusOK || rec.Body.String() != `{"configured":false,"password_set":false}`+"\n" {
		t.Fatalf("no SMTP: %d %s", rec.Code, rec.Body)
	}
	rec := serve(t, f, http.MethodPut, "/api/v1/smtp", `{"host":"smtp.example.com","username":"apikey","password":"s3cret","from":"a@example.com"}`)
	if rec.Code != http.StatusOK || f.smtpSet.Password != "s3cret" || strings.Contains(rec.Body.String(), "s3cret") ||
		!strings.Contains(rec.Body.String(), `"password_set":true`) {
		t.Fatalf("set SMTP: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/smtp", `{"host":"bad","from":"a@example.com"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad SMTP: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/smtp", `{"host":"x","from":"a@example.com","tls":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/smtp/test", `{"to":"me@example.com"}`); rec.Code != http.StatusOK || f.smtpTestTo != "me@example.com" {
		t.Fatalf("test SMTP: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/smtp", ""); rec.Code != http.StatusNoContent || f.smtpSet.Host != "" {
		t.Fatalf("delete SMTP: %d", rec.Code)
	}

	rec = serve(t, f, http.MethodPut, "/api/v1/alert-channels/ch_1/rules", `{"rules":["service_down"]}`)
	if rec.Code != http.StatusOK || len(f.channelRules) != 1 || !strings.Contains(rec.Body.String(), `"rules":["service_down"]`) {
		t.Fatalf("set rules: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodPut, "/api/v1/alert-channels/ch_1/rules", `{"rules":null}`)
	if rec.Code != http.StatusOK || f.channelRules != nil || !strings.Contains(rec.Body.String(), `"rules":null`) {
		t.Fatalf("every rule: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/alert-channels", `{"kind":"email","name":"ops","recipients":["a@example.com"],"rules":["backup_failed"]}`)
	if rec.Code != http.StatusCreated || f.channelAdded.Recipients[0] != "a@example.com" || f.channelAdded.Rules[0] != "backup_failed" {
		t.Fatalf("add email channel: %d %+v", rec.Code, f.channelAdded)
	}
}
