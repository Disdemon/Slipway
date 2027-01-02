package controlplane

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// Alert emails, through the one SMTP server in Settings. See
// docs/adr/0023-slack-and-email-alerts.md.

// SMTPView is the SMTP server as the API shows it, without the password.
type SMTPView struct {
	Configured bool `json:"configured"`
	*state.SMTPSettings
	PasswordSet bool `json:"password_set"`
}

// SMTP returns the SMTP server alert emails go through.
func (cp *ControlPlane) SMTP(ctx context.Context) (SMTPView, error) {
	m, err := cp.store.SMTPSettings(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return SMTPView{}, nil
	}
	if err != nil {
		return SMTPView{}, err
	}
	return SMTPView{Configured: true, SMTPSettings: &m, PasswordSet: m.Password != ""}, nil
}

// SetSMTP checks that dokd can connect and sign in to the server, then
// saves it. An empty password keeps the stored one for the same user of the
// same server: it goes to no other.
func (cp *ControlPlane) SetSMTP(ctx context.Context, m state.SMTPSettings) (SMTPView, error) {
	if m.Password == "" && m.Username != "" {
		if have, err := cp.store.SMTPSettings(ctx); err == nil && have.Password != "" && have.Username == strings.TrimSpace(m.Username) {
			if !strings.EqualFold(have.Host, strings.TrimSpace(m.Host)) || have.Security != "none" && m.Security == "none" {
				return SMTPView{}, invalidArg("give the password again: the one saved is for %s", have.Host)
			}
			m.Password = have.Password
		}
	}
	m, err := m.Normalized()
	if err != nil {
		return SMTPView{}, &invalidArgError{err}
	}
	if err := cp.smtpSession(ctx, m, nil); err != nil {
		return SMTPView{}, &invalidArgError{err}
	}
	if _, err := cp.store.SaveSMTPSettings(ctx, m, cp.now()); err != nil {
		return SMTPView{}, storeErr(err)
	}
	cp.events.Publish(Event{Kind: EventSettings})
	cp.log.Info("SMTP server set", "host", m.Host, "port", m.Port, "security", m.Security)
	return cp.SMTP(ctx)
}

// DeleteSMTP forgets the SMTP server. Email channels stay, and fail until
// one is set again.
func (cp *ControlPlane) DeleteSMTP(ctx context.Context) error {
	if err := cp.store.DeleteSMTPSettings(ctx); err != nil {
		return err
	}
	cp.events.Publish(Event{Kind: EventSettings})
	return nil
}

// TestSMTP sends a test email to one address.
func (cp *ControlPlane) TestSMTP(ctx context.Context, to string) error {
	addr, err := parseRecipient(to)
	if err != nil {
		return &invalidArgError{err}
	}
	m, err := cp.store.SMTPSettings(ctx)
	if err != nil {
		return storeErr(err)
	}
	test := state.Alert{Rule: "test", Subject: "a test from DokForge", Firing: true, StartedAt: cp.now(),
		Message: "If you can read this, DokForge can send you alert emails."}
	if err := cp.sendAlertEmail(ctx, m, []string{addr}, test); err != nil {
		return unavailableError{"the test email was not sent: " + err.Error()}
	}
	return nil
}

// maxRecipients caps the addresses of one email channel.
const maxRecipients = 20

// parseRecipient accepts one email address, alone or with a name, and
// returns the address alone.
func parseRecipient(s string) (string, error) {
	a, err := mail.ParseAddress(strings.TrimSpace(s))
	if err != nil || strings.ContainsAny(s, "\r\n") || len(a.Address) > 254 {
		return "", fmt.Errorf("%q is not an email address", s)
	}
	return a.Address, nil
}

const smtpTimeout = 20 * time.Second

// smtpSession connects to the server, upgrades to TLS and signs in as the
// settings say, then sends msg to the recipients (when msg is not nil).
func (cp *ControlPlane) smtpSession(ctx context.Context, m state.SMTPSettings, send func(*smtp.Client) error) error {
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()
	addr := net.JoinHostPort(m.Host, strconv.Itoa(m.Port))
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("could not reach %s: %w", addr, unwrapNet(err))
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	tlsConf := &tls.Config{ServerName: m.Host, MinVersion: tls.VersionTLS12, RootCAs: cp.smtpRoots}
	if m.Security == state.SMTPTLS {
		tc := tls.Client(conn, tlsConf)
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return fmt.Errorf("TLS with %s failed (is it really implicit TLS, usually port 465?): %w", addr, err)
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, m.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("%s does not speak SMTP: %w", addr, err)
	}
	defer c.Close()
	if m.Security == state.SMTPStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("%s does not offer STARTTLS; choose security tls (port 465) or none", addr)
		}
		if err := c.StartTLS(tlsConf); err != nil {
			return fmt.Errorf("STARTTLS with %s failed: %w", addr, err)
		}
	}
	if m.Username != "" {
		ok, mechs := c.Extension("AUTH")
		if !ok {
			return fmt.Errorf("%s does not offer sign-in (AUTH); clear the user name, or check the port and security", addr)
		}
		var auth smtp.Auth
		switch fields := strings.Fields(strings.ToUpper(mechs)); {
		case containsWord(fields, "PLAIN"):
			auth = smtp.PlainAuth("", m.Username, m.Password, m.Host)
		case containsWord(fields, "LOGIN"):
			auth = &loginAuth{user: m.Username, pass: m.Password, host: m.Host}
		default:
			return fmt.Errorf("%s offers sign-in only by %s; DokForge supports PLAIN and LOGIN", addr, mechs)
		}
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("signing in to %s failed: %w", addr, err)
		}
	}
	if send != nil {
		if err := send(c); err != nil {
			return err
		}
		// The server has the mail. An error here would have it sent again.
		_ = c.Quit()
		return nil
	}
	return c.Quit()
}

func containsWord(words []string, w string) bool {
	for _, x := range words {
		if x == w {
			return true
		}
	}
	return false
}

func unwrapNet(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err
	}
	return err
}

// loginAuth is the LOGIN mechanism, which some servers (Office 365) offer
// instead of PLAIN. Like smtp.PlainAuth, it sends the password only over
// TLS or to this machine.
type loginAuth struct{ user, pass, host string }

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	local := server.Name == "localhost" || server.Name == "127.0.0.1" || server.Name == "::1"
	if !server.TLS && !local {
		return "", nil, errors.New("unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, errors.New("wrong host name")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(from []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(from))) {
	case "username:", "user name", "username":
		return []byte(a.user), nil
	case "password:", "password":
		return []byte(a.pass), nil
	}
	return nil, fmt.Errorf("unexpected server challenge %q", from)
}

// sendAlertEmail sends one email about an alert to the recipients.
func (cp *ControlPlane) sendAlertEmail(ctx context.Context, m state.SMTPSettings, to []string, a state.Alert) error {
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return fmt.Errorf("the from address: %w", err)
	}
	msg := cp.alertEmail(from, to, a)
	return cp.smtpSession(ctx, m, func(c *smtp.Client) error {
		if err := c.Mail(from.Address); err != nil {
			return fmt.Errorf("the server refused the from address %s: %w", from.Address, err)
		}
		for _, r := range to {
			if err := c.Rcpt(r); err != nil {
				return fmt.Errorf("the server refused %s: %w", r, err)
			}
		}
		w, err := c.Data()
		if err != nil {
			return err
		}
		if _, err := w.Write(msg); err != nil {
			return err
		}
		return w.Close()
	})
}

// alertEmail is the message: plain text, quoted-printable. The email that
// says an alert resolved replies to the one that said it fired, so mail
// apps keep them in one thread.
func (cp *ControlPlane) alertEmail(from *mail.Address, to []string, a state.Alert) []byte {
	title := ruleName(a.Rule) + ": " + a.Subject
	subject := "[DokForge] " + title
	switch {
	case a.Rule == "test":
		subject = "[DokForge] Alerts work"
	case a.Rule == RuleUpdate:
		title = alertTitle(a)
		subject = "[DokForge] " + a.Subject
	case !a.Firing:
		subject = "[DokForge] Resolved: " + title
	}
	domain := "dokforge.local"
	if _, d, ok := strings.Cut(from.Address, "@"); ok && d != "" {
		domain = d
	}
	thread := fmt.Sprintf("<alert-%d@%s>", a.ID, domain)
	id := thread
	if a.Rule == "test" || a.Rule == RuleUpdate || !a.Firing {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		id = "<" + hex.EncodeToString(b) + "@" + domain + ">"
	}

	var h bytes.Buffer
	header := func(k, v string) {
		// Values from containers must not start a new header line.
		v = strings.NewReplacer("\r", " ", "\n", " ").Replace(v)
		fmt.Fprintf(&h, "%s: %s\r\n", k, v)
	}
	header("From", from.String())
	header("To", strings.Join(to, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", clipRunes(subject, 200)))
	header("Date", cp.now().Format(time.RFC1123Z))
	header("Message-ID", id)
	if a.Rule != "test" && !a.Firing {
		header("In-Reply-To", thread)
		header("References", thread)
	}
	header("Auto-Submitted", "auto-generated")
	header("X-Dokforge-Event", eventName(a))
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	h.WriteString("\r\n")

	var body strings.Builder
	switch {
	case a.Rule == "test":
		body.WriteString("DokForge alerts work.\n\n")
	case a.Rule == RuleUpdate:
		body.WriteString(title + ".\n\n")
	case a.Firing:
		body.WriteString("Firing: " + title + "\n\n")
	default:
		body.WriteString("Resolved: " + title + "\n\n")
	}
	if a.Message != "" {
		body.WriteString(clipRunes(a.Message, 4000) + "\n\n")
	}
	if link := cp.alertLink(a); link != "" {
		body.WriteString("Open in DokForge: " + link + "\n")
	}
	if a.Rule != RuleUpdate {
		body.WriteString("Started: " + a.StartedAt.UTC().Format("2006-01-02 15:04 MST") + "\n")
	}
	if a.ResolvedAt != nil {
		body.WriteString("Resolved: " + a.ResolvedAt.UTC().Format("2006-01-02 15:04 MST") + "\n")
	}
	body.WriteString("\n-- \nSent by DokForge. Choose which alerts this list gets under Alerts → Channels.\n")

	qp := quotedprintable.NewWriter(&h)
	_, _ = qp.Write([]byte(strings.ReplaceAll(body.String(), "\n", "\r\n")))
	_ = qp.Close()
	return h.Bytes()
}
