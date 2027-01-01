package controlplane

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// The alert channels of docs/adr/0082-more-alert-channels.md: chat services
// that take a webhook URL, push services for a phone, and PagerDuty.

const (
	pushoverAPI = "https://api.pushover.net/1/messages.json"
	pagerDutyUS = "https://events.pagerduty.com"
	pagerDutyEU = "https://events.eu.pagerduty.com"
)

var (
	// ntfyTopic, pushoverKey and pagerDutyKey are as their documentation
	// says; anyToken is for keys whose shape is not documented.
	ntfyTopic    = regexp.MustCompile(`^/[-_A-Za-z0-9]{1,64}$`)
	pushoverKey  = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)
	pagerDutyKey = regexp.MustCompile(`^[A-Za-z0-9]{32}$`)
	anyToken     = regexp.MustCompile(`^[!-~]{1,300}$`)
)

// keyedKinds are the channels with a key or token besides, or in place of,
// an address.
var keyedKinds = map[state.ChannelKind]bool{state.ChannelNtfy: true, state.ChannelGotify: true, state.ChannelPushover: true, state.ChannelPagerDuty: true}

// checkKeyed checks a channel of keyedKinds and returns the address and the
// secret it is kept with.
func checkKeyed(req ChannelRequest) (address, secret string, err error) {
	address = strings.TrimRight(req.URL, "/")
	if req.Kind == state.ChannelNtfy || req.Kind == state.ChannelGotify {
		if err := checkChannelURL(req.Kind, address); err != nil {
			return "", "", err
		}
	}
	if req.Kind != state.ChannelPushover && req.UserKey != "" {
		return "", "", errors.New("only Pushover channels take a user key")
	}
	switch req.Kind {
	case state.ChannelNtfy:
		if req.Token != "" && !anyToken.MatchString(req.Token) {
			return "", "", errors.New("an access token looks like tk_…: make one in your ntfy account")
		}
		return address, req.Token, nil
	case state.ChannelGotify:
		if !anyToken.MatchString(req.Token) {
			return "", "", errors.New("give the application's token: in Gotify, open Apps, make an application and copy its token")
		}
		return address, req.Token, nil
	case state.ChannelPushover:
		switch {
		case req.URL != "":
			return "", "", errors.New("a Pushover channel takes a user key and an API token, not a URL")
		case !pushoverKey.MatchString(req.UserKey):
			return "", "", errors.New("a Pushover user or group key is 30 letters and digits, shown when you sign in at pushover.net")
		case !pushoverKey.MatchString(req.Token):
			return "", "", errors.New("a Pushover API token is 30 letters and digits: make an application at pushover.net/apps/build")
		}
		return "", req.Token + ":" + req.UserKey, nil
	default: // PagerDuty
		if address != "" && address != pagerDutyUS && address != pagerDutyEU {
			return "", "", errors.New("PagerDuty's address is " + pagerDutyUS + ", or " + pagerDutyEU + " for an account in the EU")
		}
		if !pagerDutyKey.MatchString(req.Token) {
			return "", "", errors.New("a PagerDuty integration key is 32 letters and digits: on a service, add the integration Events API V2")
		}
		return cmp.Or(address, pagerDutyUS), req.Token, nil
	}
}

// alertTitle is an alert in a line, as chat messages show it.
func alertTitle(a state.Alert) string {
	switch {
	case a.Rule == "test":
		return "DokForge alerts work"
	case a.Rule == RuleUpdate:
		return "DokForge " + a.Subject
	case a.Firing:
		return "🔴 " + ruleName(a.Rule) + ": " + a.Subject
	default:
		return "✅ Resolved: " + ruleName(a.Rule) + ": " + a.Subject
	}
}

// alertTime is when what the alert tells of happened.
func alertTime(a state.Alert) time.Time {
	if a.ResolvedAt != nil {
		return a.ResolvedAt.UTC()
	}
	return a.StartedAt.UTC()
}

const alertTimeFormat = "2006-01-02 15:04 UTC"

// pick returns the value for a test or other news, a firing or a resolved
// alert.
func pick[T any](a state.Alert, news, firing, resolved T) T {
	switch {
	case a.Rule == "test" || a.Rule == RuleUpdate:
		return news
	case a.Firing:
		return firing
	default:
		return resolved
	}
}

// teamsMessage is a card for a Teams workflow's webhook. Text goes in text
// runs, which show it as it is: a text block would read it as Markdown, and an
// alert's text comes partly from containers.
func (cp *ControlPlane) teamsMessage(a state.Alert) map[string]any {
	line := func(run map[string]any) map[string]any {
		run["type"] = "TextRun"
		return map[string]any{"type": "RichTextBlock", "inlines": []any{run}}
	}
	body := []any{line(map[string]any{"text": clipRunes(alertTitle(a), 250), "weight": "Bolder", "size": "Medium", "color": pick(a, "Default", "Attention", "Good")})}
	if a.Message != "" {
		body = append(body, line(map[string]any{"text": clipRunes(a.Message, 3000)}))
	}
	body = append(body, line(map[string]any{"text": alertTime(a).Format(alertTimeFormat), "isSubtle": true, "size": "Small"}))
	card := map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.2", "body": body}
	if link := cp.alertLink(a); link != "" {
		card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open in DokForge", "url": link}}
	}
	return map[string]any{"type": "message", "attachments": []any{map[string]any{
		"contentType": "application/vnd.microsoft.card.adaptive", "contentUrl": nil, "content": card}}}
}

// googleChatMessage is a text message. The invisible word joiner after a <
// keeps text from containers from making links or mentions, such as
// <users/all>.
func (cp *ControlPlane) googleChatMessage(a state.Alert) map[string]any {
	plain := func(s string, n int) string { return clipRunes(strings.ReplaceAll(s, "<", "<\u2060"), n) }
	text := "*" + plain(alertTitle(a), 250) + "*"
	if a.Message != "" {
		text += "\n" + plain(a.Message, 3000)
	}
	text += "\n_" + alertTime(a).Format(alertTimeFormat) + "_"
	if link := cp.alertLink(a); link != "" {
		text += "\n<" + link + "|Open in DokForge>"
	}
	return map[string]any{"text": text}
}

// mattermostMessage is an attachment, which Mattermost and Rocket.Chat both
// read. Both read Markdown and mentions in it.
func (cp *ControlPlane) mattermostMessage(a state.Alert) map[string]any {
	plain := func(s string, n int) string {
		return clipRunes(strings.NewReplacer("@", "@\u2060", "[", `\[`).Replace(s), n)
	}
	title := clipRunes(strings.ReplaceAll(alertTitle(a), "@", "@\u2060"), 250)
	at := map[string]any{"fallback": title, "color": pick(a, "#71717A", "#E5484D", "#30A46C"), "title": title,
		"text": strings.TrimSpace(plain(a.Message, 3000) + "\n\n" + alertTime(a).Format(alertTimeFormat))}
	if link := cp.alertLink(a); link != "" {
		at["title_link"] = link
	}
	return map[string]any{"username": "DokForge", "attachments": []any{at}}
}

// sendKeyed sends an alert to a channel of keyedKinds.
func (cp *ControlPlane) sendKeyed(ctx context.Context, c state.AlertChannel, a state.Alert) error {
	title, link := clipRunes(alertTitle(a), 250), cp.alertLink(a)
	message := cmp.Or(a.Message, alertTitle(a))
	switch c.Kind {
	case state.ChannelNtfy:
		// JSON goes to the server's root, with the topic in it.
		u, err := url.Parse(c.URL)
		if err != nil {
			return errors.New("its address cannot be read")
		}
		topic := strings.Trim(u.Path, "/")
		u.Path = "/"
		h := http.Header{}
		if c.Secret != "" {
			h.Set("Authorization", "Bearer "+c.Secret)
		}
		// A message may be 4096 bytes, and a rune takes up to 4.
		m := map[string]any{"topic": topic, "title": title, "message": clipRunes(message, 1000), "priority": pick(a, 3, 4, 3)}
		if link != "" {
			m["click"] = link
		}
		return cp.postAlert(ctx, "ntfy", u.String(), h, m, c.Secret)
	case state.ChannelGotify:
		m := map[string]any{"title": title, "message": clipRunes(message, 3000), "priority": pick(a, 5, 8, 5)}
		if link != "" {
			m["extras"] = map[string]any{"client::notification": map[string]any{"click": map[string]any{"url": link}}}
		}
		return cp.postAlert(ctx, "Gotify", c.URL+"/message", http.Header{"X-Gotify-Key": {c.Secret}}, m, c.Secret)
	case state.ChannelPushover:
		token, user, _ := strings.Cut(c.Secret, ":")
		m := map[string]any{"token": token, "user": user, "title": title, "message": clipRunes(message, 1000), "timestamp": alertTime(a).Unix()}
		if link != "" && len(link) <= 512 {
			m["url"], m["url_title"] = link, "Open in DokForge"
		}
		return cp.postAlert(ctx, "Pushover", cp.pushoverAPI, nil, m, token, user)
	default: // PagerDuty
		// The same key ends the incident that it began. An alert's number
		// alone could be another DokForge's.
		event := map[string]any{"routing_key": c.Secret, "event_action": "trigger",
			"dedup_key": "dokforge-" + strconv.FormatInt(a.ID, 10) + "-" + strconv.FormatInt(a.StartedAt.Unix(), 10),
			"client":    "DokForge",
			"payload": map[string]any{
				"summary":        clipRunes(cmp.Or(pick(a, "A test from DokForge", "", ""), ruleName(a.Rule)+": "+a.Subject), 1000),
				"source":         clipRunes(a.Subject, 250),
				"severity":       pick(a, "info", "error", "error"),
				"timestamp":      a.StartedAt.UTC().Format(time.RFC3339),
				"component":      a.Service,
				"group":          a.Project,
				"class":          a.Rule,
				"custom_details": map[string]any{"message": clipRunes(a.Message, 3000)},
			}}
		if link != "" {
			event["client_url"] = link
		}
		// A test opens an incident and closes it again.
		if a.Firing {
			if err := cp.postAlert(ctx, "PagerDuty", c.URL+"/v2/enqueue", nil, event, c.Secret); err != nil || a.Rule != "test" {
				return err
			}
		}
		event["event_action"] = "resolve"
		return cp.postAlert(ctx, "PagerDuty", c.URL+"/v2/enqueue", nil, event, c.Secret)
	}
}

// postAlert posts JSON to a service and, if it refuses, returns what it says
// without the secrets.
func (cp *ControlPlane) postAlert(ctx context.Context, service, address string, h http.Header, message any, secrets ...string) error {
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, deliverTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("could not make the request to %s", service)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "DokForge-Alerts/1")
	resp, err := cp.alertClient().Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return fmt.Errorf("could not reach %s: %w", service, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 300 {
		return nil
	}
	why := refusal(raw)
	for _, s := range secrets {
		if s != "" {
			why = strings.ReplaceAll(why, s, "…")
		}
	}
	if why == "" {
		return fmt.Errorf("%s answered %s", service, resp.Status)
	}
	return fmt.Errorf("%s answered %s: %s", service, resp.Status, clipRunes(why, 200))
}

// refusal is what a service's JSON answer says went wrong: errors as Pushover
// and PagerDuty have it, errorDescription as Gotify does, or error as ntfy.
func refusal(raw []byte) string {
	var r struct {
		Errors           []string `json:"errors"`
		ErrorDescription string   `json:"errorDescription"`
		Error            string   `json:"error"`
		Message          string   `json:"message"`
	}
	// What does not fit the shape leaves its field empty.
	_ = json.Unmarshal(raw, &r)
	return cmp.Or(strings.Join(r.Errors, "; "), r.ErrorDescription, r.Error, r.Message)
}
