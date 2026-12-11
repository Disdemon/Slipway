package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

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

func (f *fakeControlPlane) ListAlerts(_ context.Context, firingOnly bool) ([]state.Alert, error) {
	f.firingOnly = firingOnly
	return []state.Alert{{ID: 1, Rule: "service_down", Key: "svc_secret_key", Subject: "shop/web", Firing: true}}, nil
}

func (f *fakeControlPlane) ListAlertRules(context.Context) ([]controlplane.AlertRule, error) {
	return controlplane.AlertRules, nil
}

func (f *fakeControlPlane) SetAlertRule(_ context.Context, id string, enabled bool) (controlplane.AlertRule, error) {
	f.ruleSet = fmt.Sprintf("%s=%v", id, enabled)
	return controlplane.AlertRule{ID: id, Enabled: enabled}, nil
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
	if rec := serve(t, f, http.MethodGet, "/api/v1/alert-rules", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"restart_loop"`) {
		t.Fatalf("rules: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/alert-rules/disk_full", `{"enabled":false}`); rec.Code != http.StatusOK || f.ruleSet != "disk_full=false" {
		t.Fatalf("set rule: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/alert-rules/disk_full", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("set rule without enabled: %d", rec.Code)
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
