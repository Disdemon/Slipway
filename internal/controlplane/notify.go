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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// Alert channels: see docs/adr/0014-observability.md.

// ChannelView is an alert channel as the API shows it: the URL shortened,
// because a Discord or Slack webhook URL holds its token.
type ChannelView struct {
	state.AlertChannel
	URLHint string `json:"url"`
	// Secret is set only in the reply that creates a webhook channel.
	Secret string `json:"secret,omitempty"`
}

func viewChannel(c state.AlertChannel) ChannelView {
	hint := c.URL
	if u, err := url.Parse(c.URL); err == nil && c.URL != "" {
		hint = u.Scheme + "://" + u.Host + "/…"
	}
	return ChannelView{AlertChannel: c, URLHint: hint}
}

// ChannelRequest makes an alert channel: a URL for the chat services and
// webhooks, recipients for email, a bot token and a chat for Telegram, a
// token for ntfy (optional) and Gotify beside their URL, a token and a user
// key for Pushover, and an integration key as the token for PagerDuty.
// Rules are the rules it gets; leave them out for every rule.
type ChannelRequest struct {
	Kind       state.ChannelKind `json:"kind"`
	Name       string            `json:"name"`
	URL        string            `json:"url,omitempty"`
	Recipients []string          `json:"recipients,omitempty"`
	BotToken   string            `json:"bot_token,omitempty"`
	ChatID     string            `json:"chat_id,omitempty"`
	Token      string            `json:"token,omitempty"`
	UserKey    string            `json:"user_key,omitempty"`
	Rules      []string          `json:"rules,omitempty"`
}

// discordHosts serve Discord's webhooks.
var discordHosts = map[string]bool{"discord.com": true, "discordapp.com": true, "ptb.discord.com": true, "canary.discord.com": true}

// checkChannelURL accepts a Discord or Slack webhook URL for those, and any
// http or https URL for a webhook.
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
	case state.ChannelSlack:
		if u.Scheme != "https" || strings.ToLower(u.Hostname()) != "hooks.slack.com" || !strings.HasPrefix(u.Path, "/services/") {
			return errors.New("a Slack URL looks like https://hooks.slack.com/services/…: in Slack, add the Incoming Webhooks app to a channel and copy its webhook URL")
		}
	case state.ChannelTeams:
		if host := strings.ToLower(u.Hostname()); u.Scheme != "https" || host == "teams.microsoft.com" || host == "teams.live.com" {
			return errors.New("that is not a workflow's address: in Teams, open the channel's menu, then Workflows, pick “Post to a channel when a webhook request is received” and copy the address it ends with")
		}
	case state.ChannelGoogleChat:
		if u.Scheme != "https" || strings.ToLower(u.Hostname()) != "chat.googleapis.com" || !strings.HasPrefix(u.Path, "/v1/spaces/") {
			return errors.New("a Google Chat URL looks like https://chat.googleapis.com/v1/spaces/…: in the space's menu, open Apps & integrations, then Webhooks")
		}
	case state.ChannelMattermost:
		if !strings.Contains(u.Path, "/hooks/") {
			return errors.New("a Mattermost or Rocket.Chat URL looks like https://chat.example.com/hooks/…: add an incoming webhook under Integrations")
		}
	case state.ChannelNtfy:
		if !ntfyTopic.MatchString(u.Path) || u.RawQuery != "" || u.User != nil {
			return errors.New("an ntfy address is a server and a topic, such as https://ntfy.sh/my-topic; the topic has letters, digits, - and _")
		}
	case state.ChannelGotify:
		if u.RawQuery != "" || u.User != nil {
			return errors.New("a Gotify address is the server's, such as https://gotify.example.com")
		}
	case state.ChannelWebhook:
	default:
		return errors.New("kind is discord, slack, teams, googlechat, mattermost, telegram, email, ntfy, gotify, pushover, pagerduty or webhook")
	}
	return nil
}

// checkRules accepts nil, for every rule, or a list of known rules.
func checkRules(rules []string) ([]string, error) {
	if rules == nil {
		return nil, nil
	}
	if len(rules) == 0 {
		return nil, errors.New("pick at least one rule, or leave rules out to get every rule")
	}
	out := []string{}
	for _, r := range rules {
		if !knownRule(r) {
			return nil, fmt.Errorf("there is no rule %q; see dok alerts rules", r)
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// wants says whether a channel gets alerts of a rule. Tests go everywhere.
func wants(c state.AlertChannel, rule string) bool {
	// PagerDuty wakes someone, and nothing would close the incident.
	if rule == RuleUpdate && c.Kind == state.ChannelPagerDuty {
		return false
	}
	return c.Rules == nil || rule == "test" || slices.Contains(c.Rules, rule)
}

// AddAlertChannel adds a place alerts go. A webhook's signing secret is
// in the reply, and never shown again.
func (cp *ControlPlane) AddAlertChannel(ctx context.Context, req ChannelRequest) (ChannelView, error) {
	req.Name, req.URL = strings.TrimSpace(req.Name), strings.TrimSpace(req.URL)
	rules, err := checkRules(req.Rules)
	if err != nil {
		return ChannelView{}, &invalidArgError{err}
	}
	var recipients []string
	req.BotToken, req.ChatID = strings.TrimSpace(req.BotToken), strings.TrimSpace(req.ChatID)
	if req.Kind != state.ChannelTelegram && (req.BotToken != "" || req.ChatID != "") {
		return ChannelView{}, &invalidArgError{errors.New("only Telegram channels take a bot token and a chat ID")}
	}
	req.Token, req.UserKey = strings.TrimSpace(req.Token), strings.TrimSpace(req.UserKey)
	if !keyedKinds[req.Kind] && (req.Token != "" || req.UserKey != "") {
		return ChannelView{}, &invalidArgError{errors.New("only ntfy, Gotify, Pushover and PagerDuty channels take a token")}
	}
	secret := req.BotToken
	if keyedKinds[req.Kind] {
		if len(req.Recipients) > 0 {
			return ChannelView{}, &invalidArgError{errors.New("only email channels take recipients")}
		}
		if req.URL, secret, err = checkKeyed(req); err != nil {
			return ChannelView{}, &invalidArgError{err}
		}
	} else if req.Kind == state.ChannelTelegram {
		if req.URL != "" || len(req.Recipients) > 0 {
			return ChannelView{}, &invalidArgError{errors.New("a Telegram channel takes a bot token and a chat ID, nothing else")}
		}
		if err := checkTelegram(req.BotToken, req.ChatID); err != nil {
			return ChannelView{}, &invalidArgError{err}
		}
	} else if req.Kind == state.ChannelEmail {
		if req.URL != "" {
			return ChannelView{}, &invalidArgError{errors.New("an email channel takes recipients, not a URL")}
		}
		if recipients, err = checkRecipients(req.Recipients); err != nil {
			return ChannelView{}, &invalidArgError{err}
		}
		if _, err := cp.store.SMTPSettings(ctx); errors.Is(err, state.ErrNotFound) {
			return ChannelView{}, &invalidArgError{errors.New("set up an SMTP server first: Settings → Alerts and email, or dok alerts smtp set")}
		} else if err != nil {
			return ChannelView{}, err
		}
	} else {
		if len(req.Recipients) > 0 {
			return ChannelView{}, &invalidArgError{errors.New("only email channels take recipients")}
		}
		if err := checkChannelURL(req.Kind, req.URL); err != nil {
			return ChannelView{}, &invalidArgError{err}
		}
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
	c, err := cp.store.CreateAlertChannel(ctx, state.AlertChannel{Kind: req.Kind, Name: req.Name, URL: req.URL,
		Recipients: recipients, Rules: rules, ChatID: req.ChatID, Secret: secret}, cp.now())
	if err != nil {
		return ChannelView{}, err
	}
	v := viewChannel(c)
	// A webhook's signing secret is ours to show once; a bot token is not.
	if c.Kind == state.ChannelWebhook {
		v.Secret = c.Secret
	}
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

// checkRecipients accepts 1 to maxRecipients email addresses.
func checkRecipients(list []string) ([]string, error) {
	var out []string
	for _, s := range list {
		if strings.TrimSpace(s) == "" {
			continue
		}
		a, err := parseRecipient(s)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	switch {
	case len(out) == 0:
		return nil, errors.New("give at least one email address")
	case len(out) > maxRecipients:
		return nil, fmt.Errorf("an email channel has at most %d addresses", maxRecipients)
	}
	return out, nil
}

// SetAlertChannelRules sets which rules a channel gets; nil is every rule.
func (cp *ControlPlane) SetAlertChannelRules(ctx context.Context, id string, rules []string) (ChannelView, error) {
	rules, err := checkRules(rules)
	if err != nil {
		return ChannelView{}, &invalidArgError{err}
	}
	if err := cp.store.SetAlertChannelRules(ctx, id, rules); err != nil {
		return ChannelView{}, err
	}
	chans, err := cp.ListAlertChannels(ctx)
	if err != nil {
		return ChannelView{}, err
	}
	for _, c := range chans {
		if c.ID == id {
			return c, nil
		}
	}
	return ChannelView{}, fmt.Errorf("%w: no alert channel %q", state.ErrNotFound, id)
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
		test := state.Alert{Rule: "test", Subject: "a test from DokForge", Firing: true, StartedAt: now,
			Message: "If you can read this, alerts reach this channel."}
		if err := cp.tellChannel(ctx, c, test); err != nil {
			return unavailableError{"the test did not arrive: " + err.Error()}
		}
		return nil
	}
	return fmt.Errorf("%w: no alert channel %q", state.ErrNotFound, id)
}

// sendAlert sends news that is not kept as an alert, such as of a release, to
// every channel and to the devices of members, once, and waits for them, up to
// deliverTimeout each. It returns how many got it. See alertsend.go for alerts.
func (cp *ControlPlane) sendAlert(ctx context.Context, a state.Alert) int {
	chans, err := cp.store.ListAlertChannels(ctx)
	if err != nil {
		cp.log.Warn("list alert channels", "err", err)
		return 0
	}
	var wg sync.WaitGroup
	var arrived atomic.Int64
	wg.Go(func() { arrived.Add(int64(cp.pushAlert(ctx, a))) })
	for _, c := range chans {
		if !wants(c, a.Rule) {
			continue
		}
		wg.Go(func() {
			if err := cp.tellChannel(ctx, c, a); err != nil {
				cp.log.Warn("send alert", "channel", c.Name, "rule", a.Rule, "err", err)
				return
			}
			arrived.Add(1)
		})
	}
	wg.Wait()
	return int(arrived.Load())
}

// tellChannel sends an alert to a channel, whose page shows how the last one
// went.
func (cp *ControlPlane) tellChannel(ctx context.Context, c state.AlertChannel, a state.Alert) error {
	err := cp.deliver(ctx, c, a)
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if err := cp.store.RecordAlertDelivery(ctx, c.ID, cp.now(), msg); err != nil {
		cp.log.Warn("record alert delivery", "channel", c.Name, "err", err)
	}
	return err
}

const deliverTimeout = 10 * time.Second

func (cp *ControlPlane) deliver(ctx context.Context, c state.AlertChannel, a state.Alert) error {
	var body []byte
	var err error
	switch c.Kind {
	case state.ChannelEmail:
		m, err := cp.store.SMTPSettings(ctx)
		if err != nil {
			return err
		}
		return cp.sendAlertEmail(ctx, m, c.Recipients, a)
	case state.ChannelTelegram:
		return cp.sendTelegram(ctx, c, a)
	case state.ChannelNtfy, state.ChannelGotify, state.ChannelPushover, state.ChannelPagerDuty:
		return cp.sendKeyed(ctx, c, a)
	case state.ChannelTeams:
		body, err = json.Marshal(cp.teamsMessage(a))
	case state.ChannelGoogleChat:
		body, err = json.Marshal(cp.googleChatMessage(a))
	case state.ChannelMattermost:
		body, err = json.Marshal(cp.mattermostMessage(a))
	case state.ChannelDiscord:
		body, err = json.Marshal(cp.discordMessage(a))
	case state.ChannelSlack:
		body, err = json.Marshal(cp.slackMessage(a))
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
	req.Header.Set("User-Agent", "DokForge-Alerts/1")
	if c.Kind == state.ChannelWebhook {
		ts := strconv.FormatInt(cp.now().Unix(), 10)
		req.Header.Set("X-Dokforge-Event", eventName(a))
		req.Header.Set("X-Dokforge-Timestamp", ts)
		req.Header.Set("X-Dokforge-Signature", "v1="+SignWebhook(c.Secret, ts, body))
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
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		// Slack says why in a word, such as no_service or channel_is_archived.
		if why := strings.TrimSpace(string(reply)); c.Kind == state.ChannelSlack && why != "" && len(why) < 100 {
			return fmt.Errorf("the channel answered %s: %s", resp.Status, why)
		}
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
		Timeout:   deliverTimeout,
		Transport: noMetadata,
		// A redirect could send the alert somewhere the user did not set.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func eventName(a state.Alert) string {
	switch {
	case a.Rule == "test":
		return "alert.test"
	case a.Rule == RuleUpdate:
		return "update.available"
	case a.Firing:
		return "alert.firing"
	default:
		return "alert.resolved"
	}
}

// alertLink is the Control Center page the alert is about, if dokd knows
// its public URL.
func (cp *ControlPlane) alertLink(a state.Alert) string {
	if cp.PublicURL() == "" {
		return ""
	}
	return strings.TrimSuffix(cp.PublicURL()+cp.alertPath(a), "/")
}

// alertPath is that page without the address.
func (cp *ControlPlane) alertPath(a state.Alert) string {
	if a.Service != "" {
		env := a.Environment
		if env == "" {
			env = state.DefaultEnvironment
		}
		link := fmt.Sprintf("/projects/%s/%s/services/%s", url.PathEscape(a.Project), url.PathEscape(env), url.PathEscape(a.Service))
		if a.Investigating {
			link += "/diagnosis"
		}
		return link
	}
	if a.NodeID != "" {
		return "/servers"
	}
	if a.Rule == RuleUpdate {
		return "/settings#updates"
	}
	if a.Rule == RuleCPBackup {
		return "/settings#backups"
	}
	if a.Rule == RuleUptimeDown || a.Rule == RuleCertExpiring {
		return "/uptime"
	}
	return "/"
}

func ruleName(id string) string {
	if r, ok := findRule(id); ok {
		return r.Name
	}
	if id == "test" {
		return "Test"
	}
	return id
}

// discordMessage is a Discord webhook body: one embed, red while firing,
// green once resolved.
func (cp *ControlPlane) discordMessage(a state.Alert) map[string]any {
	embed := map[string]any{
		"title":       clipRunes(alertTitle(a), 250),
		"description": clipRunes(a.Message, 2000),
		"color":       pick(a, 0x14B8A6, 0xE5484D, 0x30A46C),
		"timestamp":   alertTime(a).Format(time.RFC3339),
	}
	if link := cp.alertLink(a); link != "" {
		embed["url"] = link
	}
	// No mentions: an alert's text comes partly from containers.
	return map[string]any{"username": "DokForge", "embeds": []any{embed}, "allowed_mentions": map[string]any{"parse": []string{}}}
}

// slackMessage is a Slack incoming-webhook body: a coloured attachment,
// red while firing and green once resolved, with the title linking to the
// Control Center.
func (cp *ControlPlane) slackMessage(a state.Alert) map[string]any {
	title, color := alertTitle(a), pick(a, "#71717A", "#E5484D", "#30A46C")
	heading := "*" + slackEscape(clipRunes(title, 250)) + "*"
	if link := cp.alertLink(a); link != "" {
		heading = "*<" + link + "|" + slackEscape(clipRunes(title, 250)) + ">*"
	}
	text := heading
	if a.Message != "" {
		text += "\n" + slackEscape(clipRunes(a.Message, 2500))
	}
	at := alertTime(a)
	when := fmt.Sprintf("DokForge · <!date^%d^{date_short_pretty} at {time}|%s>", at.Unix(), at.Format(alertTimeFormat))
	return map[string]any{
		"text":         title, // for notifications
		"unfurl_links": false,
		"attachments": []any{map[string]any{
			"color": color,
			"blocks": []any{
				map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}},
				map[string]any{"type": "context", "elements": []any{map[string]any{"type": "mrkdwn", "text": when}}},
			},
		}},
	}
}

// slackEscape keeps text from containers from forming links or mentions
// such as <!channel>.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// WebhookEvent is the JSON body a webhook channel receives.
type WebhookEvent struct {
	Type  string      `json:"type"` // alert.firing, alert.resolved, alert.test or update.available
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
