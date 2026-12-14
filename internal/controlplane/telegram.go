package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Disdemon/Slipway/internal/state"
)

// Telegram alert channels send through a bot's sendMessage. See
// docs/adr/0054-telegram-and-alert-thresholds.md.

// telegramAPI is where Telegram's Bot API answers.
const telegramAPI = "https://api.telegram.org"

var (
	// telegramToken is what BotFather hands out: the bot's ID, a colon and
	// a secret. It goes into the request's path, so nothing else is let in.
	telegramToken = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{10,100}$`)
	// telegramChat is a chat's number, negative for groups and channels, or
	// a public channel's @name.
	telegramChat = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{3,31})$`)
)

func checkTelegram(token, chat string) error {
	switch {
	case !telegramToken.MatchString(token):
		return errors.New("a bot token looks like 123456789:AA…: create a bot with @BotFather and copy the token it gives")
	case !telegramChat.MatchString(chat):
		return errors.New("the chat ID is a number, such as -1001234567890 for a group or channel, or a public channel's @name")
	}
	return nil
}

// telegramEscape writes at most n characters of text for Telegram's HTML
// mode. The invisible word joiner after an @ keeps text from containers
// from mentioning anyone. It counts toward Telegram's limit, so it goes in
// before the cut.
func telegramEscape(s string, n int) string {
	return html.EscapeString(clipRunes(strings.ReplaceAll(s, "@", "@⁠"), n))
}

// telegramText is an alert as a Telegram message in HTML: a title, what
// happened, when, and a link to the Control Center.
func (cp *ControlPlane) telegramText(a state.Alert) string {
	title := "🔴 " + ruleName(a.Rule) + ": " + a.Subject
	if a.Rule == "test" {
		title = "Slipway alerts work"
	} else if !a.Firing {
		title = "✅ Resolved: " + ruleName(a.Rule) + ": " + a.Subject
	}
	at := a.StartedAt
	if a.ResolvedAt != nil {
		at = *a.ResolvedAt
	}
	out := "<b>" + telegramEscape(title, 250) + "</b>"
	// Telegram takes at most 4096 characters once the markup is read.
	if a.Message != "" {
		out += "\n" + telegramEscape(a.Message, 3000)
	}
	out += "\n<i>" + at.UTC().Format("2006-01-02 15:04 UTC") + "</i>"
	if link := cp.alertLink(a); link != "" {
		out += "\n<a href=\"" + html.EscapeString(link) + "\">Open in Slipway</a>"
	}
	return out
}

func (cp *ControlPlane) sendTelegram(ctx context.Context, c state.AlertChannel, a state.Alert) error {
	body, err := json.Marshal(map[string]any{
		"chat_id":              c.ChatID,
		"text":                 cp.telegramText(a),
		"parse_mode":           "HTML",
		"link_preview_options": map[string]any{"is_disabled": true},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, deliverTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cp.telegramAPI+"/bot"+c.Secret+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		// The error would quote the URL, which holds the token.
		return errors.New("could not make the request to Telegram")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Slipway-Alerts/1")
	resp, err := cp.alertClient().Do(req)
	if err != nil {
		// The URL holds the bot's token: say what went wrong without it.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return fmt.Errorf("could not reach Telegram: %w", err)
	}
	defer resp.Body.Close()
	var reply struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	// A reply that is not JSON leaves OK false.
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&reply)
	if resp.StatusCode < 300 && reply.OK {
		return nil
	}
	// Telegram says why, such as "Bad Request: chat not found".
	why := clipRunes(strings.ReplaceAll(reply.Description, c.Secret, "…"), 200)
	if why == "" {
		return fmt.Errorf("Telegram answered %s", resp.Status)
	}
	return fmt.Errorf("Telegram answered %s: %s", resp.Status, why)
}
