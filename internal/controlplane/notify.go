package controlplane

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

// Alert channels: see docs/adr/0014-observability.md.

// ChannelView is an alert channel as the API shows it: the URL shortened,
// because a Discord webhook URL holds its token.
type ChannelView struct {
	state.AlertChannel
	URLHint string `json:"url"`
	// Secret is set only in the reply that creates a webhook channel.
	Secret string `json:"secret,omitempty"`
}

func viewChannel(c state.AlertChannel) ChannelView {
	hint := c.URL
	if u, err := url.Parse(c.URL); err == nil {
		hint = u.Scheme + "://" + u.Host + "/…"
	}
	return ChannelView{AlertChannel: c, URLHint: hint}
}

// ChannelRequest makes an alert channel.
type ChannelRequest struct {
	Kind state.ChannelKind `json:"kind"`
	Name string            `json:"name"`
	URL  string            `json:"url"`
}

// discordHosts serve Discord's webhooks.
var discordHosts = map[string]bool{"discord.com": true, "discordapp.com": true, "ptb.discord.com": true, "canary.discord.com": true}

// checkChannelURL accepts a Discord webhook URL for Discord, and any http
// or https URL for a webhook.
func checkChannelURL(kind state.ChannelKind, raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("the URL must be an http or https address")
	}
	switch kind {
	case state.ChannelDiscord:
		host := strings.ToLower(u.Hostname())
		if u.Scheme != "https" || !discordHosts[host] ||
			!strings.HasPrefix(u.Path, "/api/webhooks/") {
			return errors.New("a Discord URL looks like https://discord.com/api/webhooks/…: in Discord, open the channel's settings, then Integrations, then Webhooks")
		}
	case state.ChannelWebhook:
	default:
		return errors.New("kind is discord or webhook")
	}
	return nil
}

// AddAlertChannel adds a place alerts go. A webhook's signing secret is
// in the reply, and never shown again.
func (cp *ControlPlane) AddAlertChannel(ctx context.Context, req ChannelRequest) (ChannelView, error) {
	req.Name, req.URL = strings.TrimSpace(req.Name), strings.TrimSpace(req.URL)
	if err := checkChannelURL(req.Kind, req.URL); err != nil {
		return ChannelView{}, &invalidArgError{err}
	}
	if len(req.URL) > 2000 {
		return ChannelView{}, &invalidArgError{errors.New("the URL is too long")}
	}
	if req.Name == "" {
		req.Name = string(req.Kind)
	}
	if len([]rune(req.Name)) > 60 {
		return ChannelView{}, &invalidArgError{errors.New("name a channel in at most 60 characters")}
	}
	c, err := cp.store.CreateAlertChannel(ctx, state.AlertChannel{Kind: req.Kind, Name: req.Name, URL: req.URL}, cp.now())
	if err != nil {
		return ChannelView{}, err
	}
	v := viewChannel(c)
	v.Secret = c.Secret
	return v, nil
}

// ListAlertChannels returns the alert channels.
func (cp *ControlPlane) ListAlertChannels(ctx context.Context) ([]ChannelView, error) {
	chans, err := cp.store.ListAlertChannels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ChannelView, len(chans))
	for i, c := range chans {
		out[i] = viewChannel(c)
	}
	return out, nil
}

// DeleteAlertChannel removes an alert channel.
func (cp *ControlPlane) DeleteAlertChannel(ctx context.Context, id string) error {
	return cp.store.DeleteAlertChannel(ctx, id)
}

// TestAlertChannel sends a test message to a channel and returns what went
// wrong, if anything.
func (cp *ControlPlane) TestAlertChannel(ctx context.Context, id string) error {
	chans, err := cp.store.ListAlertChannels(ctx)
	if err != nil {
		return err
	}
	for _, c := range chans {
		if c.ID != id {
			continue
		}
		now := cp.now()
		test := state.Alert{Rule: "test", Subject: "a test from Slipway", Firing: true, StartedAt: now,
			Message: "If you can read this, alerts reach this channel."}
		err := cp.deliver(ctx, c, test)
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		_ = cp.store.RecordAlertDelivery(ctx, c.ID, now, msg)
		if err != nil {
			return unavailableError{"the test did not arrive: " + msg}
		}
		return nil
	}
	return fmt.Errorf("%w: no alert channel %q", state.ErrNotFound, id)
}

// sendAlert sends an alert that fired or resolved to every channel at once,
// and waits for them, up to deliverTimeout each.
func (cp *ControlPlane) sendAlert(ctx context.Context, a state.Alert) {
	chans, err := cp.store.ListAlertChannels(ctx)
	if err != nil {
		cp.log.Warn("list alert channels", "err", err)
		return
	}
	var wg sync.WaitGroup
	for _, c := range chans {
		wg.Go(func() {
			err := cp.deliver(ctx, c, a)
			msg := ""
			if err != nil {
				msg = err.Error()
				cp.log.Warn("send alert", "channel", c.Name, "rule", a.Rule, "err", err)
			}
			if err := cp.store.RecordAlertDelivery(ctx, c.ID, cp.now(), msg); err != nil {
				cp.log.Warn("record alert delivery", "channel", c.Name, "err", err)
			}
		})
	}
	wg.Wait()
}

const deliverTimeout = 10 * time.Second

func (cp *ControlPlane) deliver(ctx context.Context, c state.AlertChannel, a state.Alert) error {
	var body []byte
	var err error
	switch c.Kind {
	case state.ChannelDiscord:
		body, err = json.Marshal(cp.discordMessage(a))
	default:
		body, err = json.Marshal(cp.webhookEvent(a))
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, deliverTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Slipway-Alerts/1")
	if c.Kind == state.ChannelWebhook {
		ts := strconv.FormatInt(cp.now().Unix(), 10)
		req.Header.Set("X-Slipway-Event", eventName(a))
		req.Header.Set("X-Slipway-Timestamp", ts)
		req.Header.Set("X-Slipway-Signature", "v1="+SignWebhook(c.Secret, ts, body))
	}
	resp, err := cp.alertClient().Do(req)
	if err != nil {
		// The URL may hold a token: say where without it.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return fmt.Errorf("could not reach the channel: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("the channel answered %s", resp.Status)
	}
	return nil
}

// SignWebhook is the signature a webhook receiver checks: the hex HMAC-SHA256,
// keyed with the channel's secret, of the timestamp, a dot and the body.
func SignWebhook(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func (cp *ControlPlane) alertClient() *http.Client {
	if cp.alertHTTP != nil {
		return cp.alertHTTP
	}
	return &http.Client{
		Timeout: deliverTimeout,
		// A redirect could send the alert somewhere the user did not set.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func eventName(a state.Alert) string {
	switch {
	case a.Rule == "test":
		return "alert.test"
	case a.Firing:
		return "alert.firing"
	default:
		return "alert.resolved"
	}
}

// alertLink is the Control Center page the alert is about, if slipd knows
// its public URL.
func (cp *ControlPlane) alertLink(a state.Alert) string {
	if cp.publicURL == "" {
		return ""
	}
	if a.Service != "" {
		env := a.Environment
		if env == "" {
			env = state.DefaultEnvironment
		}
		return fmt.Sprintf("%s/projects/%s/%s/services/%s", cp.publicURL, url.PathEscape(a.Project), url.PathEscape(env), url.PathEscape(a.Service))
	}
	if a.NodeID != "" {
		return cp.publicURL + "/servers"
	}
	return cp.publicURL
}

func ruleName(id string) string {
	for _, r := range AlertRules {
		if r.ID == id {
			return r.Name
		}
	}
	if id == "test" {
		return "Test"
	}
	return id
}

// discordMessage is a Discord webhook body: one embed, red while firing,
// green once resolved.
func (cp *ControlPlane) discordMessage(a state.Alert) map[string]any {
	title, color := "🔴 "+ruleName(a.Rule)+": "+a.Subject, 0xE5484D
	if a.Rule == "test" {
		title, color = "Slipway alerts work", 0x6E56CF
	} else if !a.Firing {
		title, color = "✅ Resolved: "+ruleName(a.Rule)+": "+a.Subject, 0x30A46C
	}
	embed := map[string]any{
		"title":       clipRunes(title, 250),
		"description": clipRunes(a.Message, 2000),
		"color":       color,
		"timestamp":   a.StartedAt.UTC().Format(time.RFC3339),
	}
	if a.ResolvedAt != nil {
		embed["timestamp"] = a.ResolvedAt.UTC().Format(time.RFC3339)
	}
	if link := cp.alertLink(a); link != "" {
		embed["url"] = link
	}
	// No mentions: an alert's text comes partly from containers.
	return map[string]any{"username": "Slipway", "embeds": []any{embed}, "allowed_mentions": map[string]any{"parse": []string{}}}
}

// WebhookEvent is the JSON body a webhook channel receives.
type WebhookEvent struct {
	Type  string      `json:"type"` // alert.firing, alert.resolved or alert.test
	Alert state.Alert `json:"alert"`
	Rule  string      `json:"rule_name"`
	URL   string      `json:"url,omitempty"`
}

func (cp *ControlPlane) webhookEvent(a state.Alert) WebhookEvent {
	return WebhookEvent{Type: eventName(a), Alert: a, Rule: ruleName(a.Rule), URL: cp.alertLink(a)}
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
