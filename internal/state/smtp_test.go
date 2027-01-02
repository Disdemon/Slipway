package state

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestSMTPSettings(t *testing.T) {
	s := openStore(t)
	if _, err := s.SMTPSettings(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("none yet: %v", err)
	}
	for _, bad := range []SMTPSettings{
		{Host: "", From: "a@example.com"},
		{Host: "smtp.example.com:587", From: "a@example.com"},
		{Host: "smtp.example.com", From: "not an address"},
		{Host: "smtp.example.com", From: "a@example.com\r\nBcc: x@example.com"},
		{Host: "smtp.example.com", From: "a@example.com", Security: "ssl"},
		{Host: "smtp.example.com", From: "a@example.com", Password: "pw"},
		{Host: "smtp.example.com", From: "a@example.com", Port: 70000},
	} {
		if _, err := s.SaveSMTPSettings(ctx, bad, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v saved: %v", bad, err)
		}
	}

	m, err := s.SaveSMTPSettings(ctx, SMTPSettings{Host: " smtp.example.com ", Username: "apikey", Password: "s3cret",
		From: "DokForge <alerts@example.com>"}, t0)
	if err != nil || m.Port != 587 || m.Security != SMTPStartTLS || m.From != `"DokForge" <alerts@example.com>` || m.Host != "smtp.example.com" {
		t.Fatalf("saved %+v %v", m, err)
	}
	// An empty password keeps the stored one for the same user, not for
	// another.
	if _, err := s.SaveSMTPSettings(ctx, SMTPSettings{Host: "smtp.example.com", Security: SMTPTLS, Username: "apikey", From: "alerts@example.com"}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if m, err = s.SMTPSettings(ctx); err != nil || m.Password != "s3cret" || m.Port != 465 || !m.UpdatedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("kept password: %+v %v", m, err)
	}
	if _, err := s.SaveSMTPSettings(ctx, SMTPSettings{Host: "smtp.example.com", Username: "other", From: "alerts@example.com"}, t0); err != nil {
		t.Fatal(err)
	}
	if m, _ = s.SMTPSettings(ctx); m.Password != "" {
		t.Fatal("another user's password kept")
	}
	if err := s.DeleteSMTPSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SMTPSettings(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestEmailChannelsAndRules(t *testing.T) {
	s := openStore(t)
	mail, err := s.CreateAlertChannel(ctx, AlertChannel{Kind: ChannelEmail, Name: "ops", Recipients: []string{"a@example.com", "b@example.com"},
		Rules: []string{"service_down"}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAlertChannel(ctx, AlertChannel{Kind: ChannelSlack, Name: "dev", URL: "https://hooks.slack.com/services/T/B/x"}, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	chans, err := s.ListAlertChannels(ctx)
	if err != nil || len(chans) != 2 || !slices.Equal(chans[0].Recipients, []string{"a@example.com", "b@example.com"}) ||
		!slices.Equal(chans[0].Rules, []string{"service_down"}) || chans[1].Rules != nil || len(chans[1].Recipients) != 0 {
		t.Fatalf("channels %+v %v", chans, err)
	}
	if err := s.SetAlertChannelRules(ctx, mail.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertChannelRules(ctx, chans[1].ID, []string{}); err != nil {
		t.Fatal(err)
	}
	chans, _ = s.ListAlertChannels(ctx)
	if chans[0].Rules != nil || chans[1].Rules == nil || len(chans[1].Rules) != 0 {
		t.Fatalf("rules %#v %#v", chans[0].Rules, chans[1].Rules)
	}
	if err := s.SetAlertChannelRules(ctx, "ch_nope", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing channel: %v", err)
	}
}
