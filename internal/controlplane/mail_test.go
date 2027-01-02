package controlplane

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"mime/quotedprintable"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// fakeSMTP is just enough of an SMTP server: STARTTLS when it has a
// certificate, AUTH with the mechanisms in auth, and it keeps every message.
type fakeSMTP struct {
	ln         net.Listener
	cert       *tls.Certificate
	auth       string // such as "PLAIN LOGIN"; empty offers no AUTH
	user, pass string
	// rude hangs up instead of saying goodbye.
	rude bool

	mu    sync.Mutex
	mails []fakeMail
}

type fakeMail struct {
	from string
	to   []string
	data string
}

func newFakeSMTP(t *testing.T, cert *tls.Certificate, auth string) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{ln: ln, cert: cert, auth: auth, user: "apikey", pass: "s3cret"}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSMTP) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

func (f *fakeSMTP) take() []fakeMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.mails
	f.mails = nil
	return out
}

func (f *fakeSMTP) serve(conn net.Conn) {
	defer func() { conn.Close() }()
	tp := textproto.NewConn(conn)
	secure, authed := false, false
	var m fakeMail
	reply := func(s string) { _ = tp.PrintfLine("%s", s) }
	reply("220 fake ESMTP")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO", "HELO":
			lines := []string{"fake"}
			if f.cert != nil && !secure {
				lines = append(lines, "STARTTLS")
			}
			if f.auth != "" {
				lines = append(lines, "AUTH "+f.auth)
			}
			lines = append(lines, "8BITMIME")
			for i, l := range lines {
				sep := "-"
				if i == len(lines)-1 {
					sep = " "
				}
				reply("250" + sep + l)
			}
		case "STARTTLS":
			reply("220 go ahead")
			tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*f.cert}})
			if tc.Handshake() != nil {
				return
			}
			conn, tp, secure = tc, textproto.NewConn(tc), true
		case "AUTH":
			mech, initial, _ := strings.Cut(arg, " ")
			var user, pass string
			switch strings.ToUpper(mech) {
			case "PLAIN":
				b, _ := base64.StdEncoding.DecodeString(initial)
				parts := strings.Split(string(b), "\x00")
				if len(parts) == 3 {
					user, pass = parts[1], parts[2]
				}
			case "LOGIN":
				ask := func(prompt string) string {
					reply("334 " + base64.StdEncoding.EncodeToString([]byte(prompt)))
					l, _ := tp.ReadLine()
					b, _ := base64.StdEncoding.DecodeString(l)
					return string(b)
				}
				user, pass = ask("Username:"), ask("Password:")
			}
			if user == f.user && pass == f.pass {
				authed = true
				reply("235 ok")
			} else {
				reply("535 bad credentials")
			}
		case "MAIL":
			if f.auth != "" && !authed {
				reply("530 sign in first")
				continue
			}
			addr, _, _ := strings.Cut(arg, " ") // FROM:<a@example.com> BODY=8BITMIME
			m = fakeMail{from: strings.Trim(addr[len("FROM:"):], "<>")}
			reply("250 ok")
		case "RCPT":
			addr, _, _ := strings.Cut(arg, " ")
			m.to = append(m.to, strings.Trim(addr[len("TO:"):], "<>"))
			reply("250 ok")
		case "DATA":
			reply("354 go on")
			b, _ := io.ReadAll(tp.DotReader())
			m.data = string(b)
			f.mu.Lock()
			f.mails = append(f.mails, m)
			f.mu.Unlock()
			reply("250 queued")
		case "QUIT":
			if !f.rude {
				reply("221 bye")
			}
			return
		default:
			reply("250 ok")
		}
	}
}

// testCert is a certificate for 127.0.0.1, and a pool that trusts it.
func testCert(t *testing.T) (*tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

func decodeBody(t *testing.T, data string) (headers, body string) {
	t.Helper()
	// The dot-reader has already turned CRLF into LF.
	headers, raw, _ := strings.Cut(data, "\n\n")
	b, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return headers, string(b)
}

func TestSlackAndEmailAlerts(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cp, box := observeSetup(t, &now)
	ctx := context.Background()
	cert, pool := testCert(t)
	cp.smtpRoots = pool
	srv := newFakeSMTP(t, cert, "PLAIN LOGIN")

	// Slack takes a Slack webhook URL only.
	for _, bad := range []string{"https://hooks.slack.com/workflows/x", "http://hooks.slack.com/services/T/B/x", "https://slack.com/services/x"} {
		if _, err := cp.AddAlertChannel(ctx, ChannelRequest{Kind: state.ChannelSlack, URL: bad}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	slack, err := cp.AddAlertChannel(ctx, ChannelRequest{Kind: state.ChannelSlack, Name: "ops", URL: "https://hooks.slack.com/services/T1/B2/tok3n"})
	if err != nil || slack.URLHint != "https://hooks.slack.com/…" || slack.Rules != nil {
		t.Fatalf("slack = %+v %v", slack, err)
	}

	// Email needs an SMTP server first, and real addresses.
	if _, err := cp.AddAlertChannel(ctx, ChannelRequest{Kind: state.ChannelEmail, Recipients: []string{"a@example.com"}}); !errors.Is(err, ErrInvalidArgument) ||
		!strings.Contains(err.Error(), "SMTP") {
		t.Fatalf("email without SMTP: %v", err)
	}
	smtpAt := state.SMTPSettings{Host: "127.0.0.1", Port: srv.port(), Username: "apikey", Password: "wrong", From: "DokForge <alerts@example.com>"}
	if _, err := cp.SetSMTP(ctx, smtpAt); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "signing in") {
		t.Fatalf("wrong password saved: %v", err)
	}
	smtpAt.Password = "s3cret"
	view, err := cp.SetSMTP(ctx, smtpAt)
	if err != nil || !view.Configured || !view.PasswordSet || view.Security != state.SMTPStartTLS {
		t.Fatalf("set SMTP: %+v %v", view, err)
	}
	// Saving again without the password keeps it.
	smtpAt.Password = ""
	if _, err := cp.SetSMTP(ctx, smtpAt); err != nil {
		t.Fatalf("set SMTP again: %v", err)
	}
	// It goes to no other server, nor over a connection without TLS.
	elsewhere := smtpAt
	elsewhere.Host = "localhost"
	open := smtpAt
	open.Security = state.SMTPNone
	for _, m := range []state.SMTPSettings{elsewhere, open} {
		if _, err := cp.SetSMTP(ctx, m); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "password again") {
			t.Fatalf("%s %s took the saved password: %v", m.Host, m.Security, err)
		}
	}
	if out, _ := json.Marshal(view); strings.Contains(string(out), "s3cret") {
		t.Fatalf("the password is shown: %s", out)
	}
	for _, req := range []ChannelRequest{
		{Kind: state.ChannelEmail},
		{Kind: state.ChannelEmail, Recipients: []string{"not an address"}},
		{Kind: state.ChannelEmail, Recipients: []string{"a@example.com"}, URL: "https://x"},
		{Kind: state.ChannelEmail, Recipients: []string{"a@example.com"}, Rules: []string{}},
		{Kind: state.ChannelEmail, Recipients: []string{"a@example.com"}, Rules: []string{"made_up"}},
		{Kind: state.ChannelSlack, URL: "https://hooks.slack.com/services/x", Recipients: []string{"a@example.com"}},
	} {
		if _, err := cp.AddAlertChannel(ctx, req); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", req, err)
		}
	}
	email, err := cp.AddAlertChannel(ctx, ChannelRequest{Kind: state.ChannelEmail, Name: "on-call",
		Recipients: []string{"Ops <ops@example.com>", "dev@example.com", "ops@example.com", ""}, Rules: []string{RuleServiceDown}})
	if err != nil || len(email.Recipients) != 2 || email.URLHint != "" || len(email.Rules) != 1 {
		t.Fatalf("email = %+v %v", email, err)
	}

	// A test reaches each.
	if err := cp.TestAlertChannel(ctx, email.ID); err != nil {
		t.Fatalf("test email: %v", err)
	}
	if mails := srv.take(); len(mails) != 1 || mails[0].from != "alerts@example.com" || len(mails[0].to) != 2 ||
		!strings.Contains(mails[0].data, "Subject: [DokForge] Alerts work") {
		t.Fatalf("test mail %+v", mails)
	}
	if err := cp.TestSMTP(ctx, "me@example.com"); err != nil {
		t.Fatalf("test SMTP: %v", err)
	}
	if mails := srv.take(); len(mails) != 1 || mails[0].to[0] != "me@example.com" {
		t.Fatalf("SMTP test mail %+v", mails)
	}
	if err := cp.TestAlertChannel(ctx, slack.ID); err != nil {
		t.Fatal(err)
	}
	box.take()

	// A rule the email channel does not get goes to Slack only. Text from
	// containers cannot mention everyone.
	deploy := state.Alert{ID: 7, Rule: RuleDeployFailed, Subject: "shop/web", Project: "shop", Service: "web", Firing: true,
		StartedAt: now, Message: "build failed: <!channel> & <@U123>"}
	cp.sendAlert(ctx, deploy)
	if mails := srv.take(); len(mails) != 0 {
		t.Fatalf("email got a rule it did not pick: %+v", mails)
	}
	sent := box.take()
	if len(sent) != 1 || sent[0].host != "hooks.slack.com" {
		t.Fatalf("slack deliveries %+v", sent)
	}
	var msg struct {
		Text        string `json:"text"`
		Attachments []struct {
			Color  string `json:"color"`
			Blocks []struct {
				Text     struct{ Text string } `json:"text"`
				Elements []struct{ Text string }
			} `json:"blocks"`
		} `json:"attachments"`
	}
	if err := json.Unmarshal(sent[0].body, &msg); err != nil {
		t.Fatal(err)
	}
	text := msg.Attachments[0].Blocks[0].Text.Text
	if msg.Attachments[0].Color != "#E5484D" || !strings.HasPrefix(text, "*<https://dok.example.com/projects/shop/production/services/web|🔴 Deploy failed: shop/web>*\n") ||
		!strings.Contains(text, "&lt;!channel&gt; &amp; &lt;@U123&gt;") || !strings.Contains(msg.Attachments[0].Blocks[1].Elements[0].Text, "<!date^") {
		t.Fatalf("slack message %s", sent[0].body)
	}

	// Service down goes to both; resolving it replies in the same thread.
	down := state.Alert{ID: 8, Rule: RuleServiceDown, Subject: "shop/web", Project: "shop", Service: "web", Firing: true,
		StartedAt: now, Message: "exited with 1\r\nBcc: evil@example.com"}
	cp.sendAlert(ctx, down)
	mails := srv.take()
	if len(mails) != 1 || len(box.take()) != 1 {
		t.Fatalf("service down: %d mails", len(mails))
	}
	headers, body := decodeBody(t, mails[0].data)
	for _, want := range []string{"Subject: [DokForge] Service down: shop/web", "To: ops@example.com, dev@example.com",
		"Message-ID: <alert-8@example.com>", `From: "DokForge" <alerts@example.com>`, "Auto-Submitted: auto-generated"} {
		if !strings.Contains(headers, want) {
			t.Errorf("headers lack %q:\n%s", want, headers)
		}
	}
	if strings.Contains(headers, "Bcc") || !strings.Contains(body, "Open in DokForge: https://dok.example.com/projects/shop/production/services/web") {
		t.Fatalf("mail:\n%s\n\n%s", headers, body)
	}
	resolved := now.Add(5 * time.Minute)
	down.Firing, down.ResolvedAt = false, &resolved
	cp.sendAlert(ctx, down)
	mails = srv.take()
	if len(mails) != 1 {
		t.Fatalf("resolved: %d mails", len(mails))
	}
	headers, body = decodeBody(t, mails[0].data)
	if !strings.Contains(headers, "Subject: [DokForge] Resolved: Service down: shop/web") || !strings.Contains(headers, "In-Reply-To: <alert-8@example.com>") ||
		strings.Contains(headers, "Message-ID: <alert-8@") || !strings.Contains(body, "Resolved: 2026-12-11 12:05 UTC") {
		t.Fatalf("resolved mail:\n%s\n\n%s", headers, body)
	}

	// Rules can change: every rule again.
	if v, err := cp.SetAlertChannelRules(ctx, email.ID, nil); err != nil || v.Rules != nil {
		t.Fatalf("all rules: %+v %v", v, err)
	}
	cp.sendAlert(ctx, deploy)
	if len(srv.take()) != 1 {
		t.Fatal("email did not get every rule")
	}
	if _, err := cp.SetAlertChannelRules(ctx, email.ID, []string{"nope"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("unknown rule: %v", err)
	}

	// Without the SMTP server, email channels fail and say why.
	if err := cp.DeleteSMTP(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cp.TestAlertChannel(ctx, email.ID); err == nil || !strings.Contains(err.Error(), "SMTP") {
		t.Fatalf("test without SMTP: %v", err)
	}
}

func TestSMTPSessions(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	cert, pool := testCert(t)
	cp.smtpRoots = pool

	// LOGIN when the server offers no PLAIN (Office 365).
	login := newFakeSMTP(t, cert, "LOGIN")
	m := state.SMTPSettings{Host: "127.0.0.1", Port: login.port(), Security: state.SMTPStartTLS, Username: "apikey", Password: "s3cret", From: "a@example.com"}
	if err := cp.sendAlertEmail(ctx, m, []string{"b@example.com"}, state.Alert{Rule: "test", StartedAt: now}); err != nil {
		t.Fatalf("LOGIN: %v", err)
	}
	if len(login.take()) != 1 {
		t.Fatal("no mail over LOGIN")
	}

	// A mail it took is sent, however it ends the connection: an error would
	// have it sent again.
	rude := newFakeSMTP(t, nil, "")
	rude.rude = true
	m = state.SMTPSettings{Host: "127.0.0.1", Port: rude.port(), Security: state.SMTPNone, From: "a@example.com"}
	if err := cp.sendAlertEmail(ctx, m, []string{"b@example.com"}, state.Alert{Rule: "test", StartedAt: now}); err != nil || len(rude.take()) != 1 {
		t.Fatalf("no goodbye: %v", err)
	}

	// STARTTLS is required when asked for.
	plain := newFakeSMTP(t, nil, "")
	m = state.SMTPSettings{Host: "127.0.0.1", Port: plain.port(), Security: state.SMTPStartTLS, From: "a@example.com"}
	if err := cp.smtpSession(ctx, m, nil); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("no STARTTLS: %v", err)
	}
	// A relay without TLS or sign-in works when chosen.
	m.Security = state.SMTPNone
	if err := cp.smtpSession(ctx, m, nil); err != nil {
		t.Fatalf("plain relay: %v", err)
	}
	m.Username, m.Password = "apikey", "s3cret"
	if err := cp.smtpSession(ctx, m, nil); err == nil || !strings.Contains(err.Error(), "AUTH") {
		t.Fatalf("no AUTH offered: %v", err)
	}
	// Implicit TLS to a server that does not speak it fails clearly.
	m = state.SMTPSettings{Host: "127.0.0.1", Port: plain.port(), Security: state.SMTPTLS, From: "a@example.com"}
	if err := cp.smtpSession(ctx, m, nil); err == nil || !strings.Contains(err.Error(), "TLS") {
		t.Fatalf("implicit TLS to plain: %v", err)
	}
	// Nothing listening.
	m.Port, m.Security = closedPort(t), state.SMTPNone
	if err := cp.smtpSession(ctx, m, nil); err == nil || !strings.Contains(err.Error(), "could not reach") {
		t.Fatalf("closed port: %v", err)
	}
}

func closedPort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return p
}
