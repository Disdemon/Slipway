package controlplane

import (
	"context"
	"io"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/upgrade"
	"github.com/Disdemon/DokForge/internal/version"
)

func TestTellOfRelease(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	box := &postbox{}
	cp.alertHTTP = &http.Client{Transport: box}
	cp.upgrades = newUpgrades(UpgradeConfig{}, t.TempDir())
	old := version.Version
	version.Version = "v0.1.0"
	t.Cleanup(func() { version.Version = old })
	tell := func(rel upgrade.Release) []postboxPost {
		t.Helper()
		if err := cp.tellOfRelease(ctx, rel); err != nil {
			t.Fatal(err)
		}
		return box.take()
	}
	v2 := upgrade.Release{Version: "v0.2.0", URL: "https://github.com/o/r/releases/tag/v0.2.0", Summary: "It closes a gap.", Security: true}

	// With no channel nobody was told, so the first channel still hears of it.
	if got := tell(v2); len(got) != 0 {
		t.Fatalf("sent %d without a channel", len(got))
	}
	for _, c := range []ChannelRequest{
		{Kind: "webhook", URL: "https://hook.example.com/x"},
		{Kind: "ntfy", URL: "https://ntfy.sh/topic"},
		{Kind: "pagerduty", Token: strings.Repeat("0f", 16)},
		{Kind: "discord", URL: "https://discord.com/api/webhooks/1/x", Rules: []string{RuleServiceDown}},
	} {
		if _, err := cp.AddAlertChannel(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	// Refused everywhere: it is tried again the next time.
	box.reply = func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }
	if got := tell(v2); len(got) != 2 {
		t.Fatalf("tried %d channels, want the webhook and ntfy", len(got))
	}
	box.reply = nil
	got := tell(v2)
	if len(got) != 2 {
		t.Fatalf("sent %d, want the webhook and ntfy", len(got))
	}
	for _, p := range got {
		switch p.Host {
		case "hook.example.com":
			if p.Header.Get("X-Dokforge-Event") != "update.available" || p.Body["type"] != "update.available" ||
				p.Body["url"] != "https://dok.example.com/settings#updates" {
				t.Errorf("webhook %s", p.Raw)
			}
		case "ntfy.sh":
			msg, _ := p.Body["message"].(string)
			if p.Body["title"] != "DokForge v0.2.0 is out, with a security fix" || p.Body["priority"] != 3.0 ||
				!strings.HasPrefix(msg, "It closes a gap.\n\nYou have v0.1.0.") || !strings.Contains(msg, v2.URL) {
				t.Errorf("ntfy %s", p.Raw)
			}
		default:
			t.Errorf("sent to %s", p.Host)
		}
	}

	// Once for each version, also after a restart, which reads the same file.
	if got := tell(v2); len(got) != 0 {
		t.Errorf("told %d channels again", len(got))
	}
	// It is news, not an alert that fires and ends.
	if list, err := cp.ListAlerts(ctx, false, nil); err != nil || len(list) != 0 {
		t.Errorf("stored as %+v, %v", list, err)
	}

	// Switched off it is quiet, and on again it catches up.
	v3 := upgrade.Release{Version: "v0.3.0"}
	off, on := false, true
	if err := cp.store.SetAlertRule(ctx, state.AlertRuleSetting{Rule: RuleUpdate, Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if got := tell(v3); len(got) != 0 {
		t.Errorf("switched off, it told %d channels", len(got))
	}
	if err := cp.store.SetAlertRule(ctx, state.AlertRuleSetting{Rule: RuleUpdate, Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if got := tell(v3); len(got) != 2 || strings.Contains(got[0].Raw+got[1].Raw, "security") {
		t.Errorf("switched on again: %+v", got)
	}

	// By email it reads as news too.
	m, err := mail.ReadMessage(strings.NewReader(string(cp.alertEmail(&mail.Address{Address: "a@example.com"}, []string{"b@example.com"},
		state.Alert{Rule: RuleUpdate, Subject: "v0.3.0 is out", Firing: true, StartedAt: now, Message: "You have v0.1.0."}))))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(quotedprintable.NewReader(m.Body))
	if s := m.Header.Get("Subject"); s != "[DokForge] v0.3.0 is out" {
		t.Errorf("subject %q", s)
	}
	if s := string(body); !strings.HasPrefix(s, "DokForge v0.3.0 is out.\r\n\r\nYou have v0.1.0.") || strings.Contains(s, "Firing") || strings.Contains(s, "Started") {
		t.Errorf("email %q", s)
	}
}
