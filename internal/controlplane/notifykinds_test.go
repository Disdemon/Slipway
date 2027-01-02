package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// postbox keeps what alert channels post to it, whatever host they meant.
type postbox struct {
	mu    sync.Mutex
	got   []postboxPost
	reply func(http.ResponseWriter)
}

type postboxPost struct {
	Host, Path string
	Header     http.Header
	Body       map[string]any
	Raw        string
}

func (i *postbox) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	p := postboxPost{Host: r.URL.Host, Path: r.URL.Path, Header: r.Header, Raw: string(raw)}
	_ = json.Unmarshal(raw, &p.Body)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.got = append(i.got, p)
	rec := httptest.NewRecorder()
	if i.reply != nil {
		i.reply(rec)
	}
	return rec.Result(), nil
}

func (i *postbox) take() []postboxPost {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := i.got
	i.got = nil
	return out
}

func TestMoreAlertChannels(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	box := &postbox{}
	cp.alertHTTP = &http.Client{Transport: box}

	key30, user30, key32 := strings.Repeat("aB3", 10), strings.Repeat("uZ9", 10), strings.Repeat("0f", 16)
	const token = "tk_secret-value"
	type req = ChannelRequest
	for _, bad := range []req{
		{Kind: "teams", URL: "https://teams.microsoft.com/l/channel/19"},
		{Kind: "teams", URL: "http://prod-1.westus.logic.azure.com/workflows/x"},
		{Kind: "googlechat", URL: "https://chat.google.com/room/x"},
		{Kind: "mattermost", URL: "https://chat.example.com/team/channel"},
		{Kind: "mattermost", URL: "https://chat.example.com/hooks/x", Token: token},
		{Kind: "ntfy", URL: "https://ntfy.sh"},
		{Kind: "ntfy", URL: "https://ntfy.sh/a/b"},
		{Kind: "ntfy", URL: "https://ntfy.sh/topic", Token: "two words\r\nX: y"},
		{Kind: "ntfy", URL: "https://ntfy.sh/topic", UserKey: user30},
		{Kind: "gotify", URL: "https://push.example.com"},
		{Kind: "pushover", Token: key30},
		{Kind: "pushover", Token: key30, UserKey: user30, URL: "https://example.com"},
		{Kind: "pagerduty", Token: "short"},
		{Kind: "pagerduty", Token: key32, URL: "https://evil.example"},
		{Kind: "pagerduty", Token: key32, Recipients: []string{"a@example.com"}},
	} {
		_, err := cp.AddAlertChannel(ctx, bad)
		if !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		} else if bad.Token != "" && strings.Contains(err.Error(), bad.Token) {
			t.Errorf("%s: the error shows the token", bad.Kind)
		}
	}

	alert := state.Alert{ID: 7, Rule: RuleServiceDown, Subject: "shop/web", Project: "shop", Service: "web", Firing: true, StartedAt: now,
		Message: "exited: <users/all> @channel [x](https://evil.example)"}
	const link = "https://dok.example.com/projects/shop/production/services/web"
	done := now.Add(time.Minute)
	resolved := alert
	resolved.Firing, resolved.ResolvedAt = false, &done

	for _, c := range []struct {
		req        req
		host, path string
		secrets    []string
		check      func(t *testing.T, p postboxPost)
	}{
		{req{Kind: "teams", URL: "https://prod-1.westus.logic.azure.com/workflows/x/triggers/manual?sig=abc"}, "prod-1.westus.logic.azure.com", "/workflows/x/triggers/manual", []string{"sig=abc"},
			func(t *testing.T, p postboxPost) {
				if !strings.Contains(p.Raw, `"TextRun"`) || strings.Contains(p.Raw, `"TextBlock"`) || !strings.Contains(p.Raw, `"url":"`+link+`"`) {
					t.Errorf("card %s", p.Raw)
				}
			}},
		{req{Kind: "googlechat", URL: "https://chat.googleapis.com/v1/spaces/A/messages?key=k&token=t0ken"}, "chat.googleapis.com", "/v1/spaces/A/messages", []string{"t0ken"},
			func(t *testing.T, p postboxPost) {
				text, _ := p.Body["text"].(string)
				if !strings.HasPrefix(text, "*🔴 Service down: shop/web*\n") || strings.Contains(text, "<users/all>") || !strings.Contains(text, "<"+link+"|Open in DokForge>") {
					t.Errorf("text %q", text)
				}
			}},
		{req{Kind: "mattermost", URL: "https://chat.example.com/hooks/h00k"}, "chat.example.com", "/hooks/h00k", []string{"h00k"},
			func(t *testing.T, p postboxPost) {
				at := p.Body["attachments"].([]any)[0].(map[string]any)
				text := at["text"].(string)
				if at["title_link"] != link || strings.Contains(text, "@channel") || strings.Contains(text, " [x]") {
					t.Errorf("attachment %v", at)
				}
			}},
		{req{Kind: "ntfy", URL: "https://ntfy.sh/my-topic/", Token: token}, "ntfy.sh", "/", []string{token, "my-topic"},
			func(t *testing.T, p postboxPost) {
				if p.Header.Get("Authorization") != "Bearer "+token || p.Body["topic"] != "my-topic" || p.Body["click"] != link || p.Body["priority"] != 4.0 {
					t.Errorf("ntfy %v %s", p.Header, p.Raw)
				}
			}},
		{req{Kind: "gotify", URL: "https://push.example.com/gotify/", Token: token}, "push.example.com", "/gotify/message", []string{token},
			func(t *testing.T, p postboxPost) {
				if p.Header.Get("X-Gotify-Key") != token || p.Body["title"] != "🔴 Service down: shop/web" || !strings.Contains(p.Raw, link) {
					t.Errorf("gotify %v %s", p.Header, p.Raw)
				}
			}},
		{req{Kind: "pushover", Token: key30, UserKey: user30}, "api.pushover.net", "/1/messages.json", []string{key30, user30},
			func(t *testing.T, p postboxPost) {
				if p.Body["token"] != key30 || p.Body["user"] != user30 || p.Body["url"] != link {
					t.Errorf("pushover %s", p.Raw)
				}
			}},
		{req{Kind: "pagerduty", Token: key32, URL: "https://events.eu.pagerduty.com"}, "events.eu.pagerduty.com", "/v2/enqueue", []string{key32},
			func(t *testing.T, p postboxPost) {
				if p.Body["routing_key"] != key32 || p.Body["event_action"] != "trigger" || p.Body["dedup_key"] == "" {
					t.Errorf("pagerduty %s", p.Raw)
				}
			}},
	} {
		t.Run(string(c.req.Kind), func(t *testing.T) {
			added, err := cp.AddAlertChannel(ctx, c.req)
			if err != nil {
				t.Fatal(err)
			}
			defer cp.DeleteAlertChannel(ctx, added.ID)
			list, err := cp.ListAlertChannels(ctx)
			if err != nil {
				t.Fatal(err)
			}
			shown, _ := json.Marshal([]any{added, list})
			for _, s := range c.secrets {
				if strings.Contains(string(shown), s) {
					t.Errorf("shows its secret: %s", shown)
				}
			}
			cp.sendAlert(ctx, alert)
			got := box.take()
			if len(got) != 1 || got[0].Host != c.host || got[0].Path != c.path || got[0].Header.Get("Content-Type") != "application/json" {
				t.Fatalf("sent %+v", got)
			}
			c.check(t, got[0])

			cp.sendAlert(ctx, resolved)
			end := box.take()
			if len(end) != 1 {
				t.Fatalf("resolved: %+v", end)
			}
			if c.req.Kind == "pagerduty" {
				if end[0].Body["event_action"] != "resolve" || end[0].Body["dedup_key"] != got[0].Body["dedup_key"] {
					t.Errorf("it does not end the incident: %s", end[0].Raw)
				}
			} else if !strings.Contains(end[0].Raw, "✅ Resolved: Service down: shop/web") {
				t.Errorf("resolved: %s", end[0].Raw)
			}

			if err := cp.TestAlertChannel(ctx, added.ID); err != nil {
				t.Fatal(err)
			}
			if n := len(box.take()); n != 1 && (c.req.Kind != "pagerduty" || n != 2) {
				t.Errorf("a test sent %d messages", n)
			}

			// A refusal never shows the secret.
			box.reply = func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"status": 0, "errors": []string{"bad key " + strings.Join(c.secrets, " ")}})
			}
			err = cp.TestAlertChannel(ctx, added.ID)
			box.reply = nil
			box.take()
			if err == nil || !strings.Contains(err.Error(), "400") {
				t.Fatalf("refused: %v", err)
			}
			for _, s := range c.secrets {
				if s != "my-topic" && strings.Contains(err.Error(), s) {
					t.Errorf("the error shows the secret: %v", err)
				}
			}
			if keyedKinds[c.req.Kind] && !strings.Contains(err.Error(), "bad key") {
				t.Errorf("it does not say why: %v", err)
			}
		})
	}
}
