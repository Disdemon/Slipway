package state

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// SMTP security modes.
const (
	SMTPStartTLS = "starttls" // plain connection upgraded with STARTTLS, usually port 587
	SMTPTLS      = "tls"      // TLS from the start, usually port 465
	SMTPNone     = "none"     // no TLS: only for a relay on the same server or network
)

// SMTPSettings is the mail server alert emails go through. See
// docs/adr/0023-slack-and-email-alerts.md.
type SMTPSettings struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"`
	Username string `json:"username,omitempty"`
	// Password is never shown by the API.
	Password  string    `json:"-"`
	From      string    `json:"from"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Normalized checks the settings and fills in defaults: STARTTLS, and the
// usual port for the security mode.
func (s SMTPSettings) Normalized() (SMTPSettings, error) {
	s.Host = strings.TrimSpace(s.Host)
	s.Username = strings.TrimSpace(s.Username)
	s.From = strings.TrimSpace(s.From)
	if s.Security == "" {
		s.Security = SMTPStartTLS
	}
	switch {
	case s.Host == "" || strings.ContainsAny(s.Host, " /@[]\r\n") || (strings.Contains(s.Host, ":") && net.ParseIP(s.Host) == nil):
		return s, errors.New("give the SMTP server's host name, such as smtp.example.com")
	case s.Security != SMTPStartTLS && s.Security != SMTPTLS && s.Security != SMTPNone:
		return s, errors.New("security is starttls, tls or none")
	case s.Port < 0 || s.Port > 65535:
		return s, errors.New("the port is a number from 1 to 65535")
	case strings.ContainsAny(s.Username+s.Password, "\r\n"):
		return s, errors.New("the user name and password cannot hold line breaks")
	case s.Password != "" && s.Username == "":
		return s, errors.New("give the user name with the password")
	}
	if s.Port == 0 {
		s.Port = map[string]int{SMTPStartTLS: 587, SMTPTLS: 465, SMTPNone: 25}[s.Security]
	}
	from, err := mail.ParseAddress(s.From)
	if err != nil || strings.ContainsAny(s.From, "\r\n") {
		return s, fmt.Errorf("the from address %q is not an email address, such as Slipway <alerts@example.com>", s.From)
	}
	s.From = from.String()
	return s, nil
}

// SMTPSettings implements Store.
func (s *PostgresStore) SMTPSettings(ctx context.Context) (SMTPSettings, error) {
	var m SMTPSettings
	err := s.pool.QueryRow(ctx, `SELECT host, port, security, username, password, from_address, updated_at FROM smtp_settings`).
		Scan(&m.Host, &m.Port, &m.Security, &m.Username, &m.Password, &m.From, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, kindError(ErrNotFound, errors.New("no SMTP server is set; set one in Settings or with slip alerts smtp set"))
	}
	if err != nil {
		return m, err
	}
	m.Password, err = s.keys.openString(settingsScope, labelSMTPPassword, m.Password)
	return m, err
}

// SaveSMTPSettings implements Store. An empty password keeps the stored
// one, as long as the user name is the same.
func (s *PostgresStore) SaveSMTPSettings(ctx context.Context, m SMTPSettings, now time.Time) (SMTPSettings, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if m.Password == "" && m.Username != "" {
			var user, pw string
			err := tx.QueryRow(ctx, "SELECT username, password FROM smtp_settings").Scan(&user, &pw)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if user == strings.TrimSpace(m.Username) {
				if m.Password, err = s.keys.openString(settingsScope, labelSMTPPassword, pw); err != nil {
					return err
				}
			}
		}
		var err error
		if m, err = m.Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		m.UpdatedAt = now
		sealed, err := s.keys.sealString(settingsScope, labelSMTPPassword, m.Password)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO smtp_settings (host, port, security, username, password, from_address, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)
			 ON CONFLICT (singleton) DO UPDATE SET host = EXCLUDED.host, port = EXCLUDED.port, security = EXCLUDED.security,
			   username = EXCLUDED.username, password = EXCLUDED.password, from_address = EXCLUDED.from_address,
			   updated_at = EXCLUDED.updated_at`,
			m.Host, m.Port, m.Security, m.Username, sealed, m.From, now)
		return err
	})
	return m, err
}

// DeleteSMTPSettings implements Store.
func (s *PostgresStore) DeleteSMTPSettings(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM smtp_settings")
	return err
}
