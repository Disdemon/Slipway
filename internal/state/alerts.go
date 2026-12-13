package state

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ChannelKind is where an alert channel sends.
type ChannelKind string

const (
	ChannelDiscord ChannelKind = "discord"
	ChannelWebhook ChannelKind = "webhook"
	ChannelSlack   ChannelKind = "slack"
	ChannelEmail   ChannelKind = "email"
)

// AlertChannel is a place alerts are sent to.
type AlertChannel struct {
	ID   string      `json:"id"`
	Kind ChannelKind `json:"kind"`
	Name string      `json:"name"`
	// URL holds a Discord or Slack webhook's token, so the API shows it
	// shortened. Email channels have none.
	URL string `json:"-"`
	// Recipients are an email channel's addresses.
	Recipients []string `json:"recipients,omitempty"`
	// Rules are the rules the channel gets; nil is every rule.
	Rules []string `json:"rules"`
	// Secret signs a webhook's body. The API shows it once, when the
	// channel is made.
	Secret     string     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSentAt *time.Time `json:"last_sent_at,omitempty"`
	LastError  string     `json:"last_error,omitempty"`
}

// MaxAlertChannels caps the channels there can be.
const MaxAlertChannels = 20

// Alert is one time a rule's condition held.
type Alert struct {
	ID   int64  `json:"id"`
	Rule string `json:"rule"`
	// Key names what the alert is about, unique among firing alerts of
	// the rule, such as a service's ID.
	Key         string     `json:"-"`
	Subject     string     `json:"subject"`
	Project     string     `json:"project,omitempty"`
	Environment string     `json:"environment,omitempty"`
	Service     string     `json:"service,omitempty"`
	NodeID      string     `json:"node_id,omitempty"`
	Message     string     `json:"message"`
	Firing      bool       `json:"firing"`
	StartedAt   time.Time  `json:"started_at"`
	ResolvedAt  *time.Time `json:"resolved_at,omitempty"`
	// Investigating says the AI started a diagnosis when it fired; it is
	// set on the notification only, not stored.
	Investigating bool `json:"investigating,omitempty"`
}

// CreateAlertChannel implements Store. A webhook gets a new signing
// secret.
func (s *PostgresStore) CreateAlertChannel(ctx context.Context, c AlertChannel, now time.Time) (AlertChannel, error) {
	c.ID, c.CreatedAt = newID("ch"), now
	if c.Kind == ChannelWebhook {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		c.Secret = "whsec_" + hex.EncodeToString(b)
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE alert_channels IN EXCLUSIVE MODE"); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM alert_channels").Scan(&n); err != nil {
			return err
		}
		if n >= MaxAlertChannels {
			return kindError(ErrConflict, fmt.Errorf("there are already %d alert channels", n))
		}
		if c.Recipients == nil {
			c.Recipients = []string{}
		}
		url, secret := c.URL, c.Secret
		if err := s.keys.sealStrings(settingsScope, labelChannelURL, &url, labelChannelSecret, &secret); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO alert_channels (id, kind, name, url, secret, created_at, recipients, rules)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			c.ID, c.Kind, c.Name, url, secret, c.CreatedAt, c.Recipients, c.Rules)
		return err
	})
	return c, err
}

// ListAlertChannels implements Store.
func (s *PostgresStore) ListAlertChannels(ctx context.Context) ([]AlertChannel, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, kind, name, url, secret, created_at, last_sent_at, last_error, recipients, rules
		FROM alert_channels ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AlertChannel{}
	for rows.Next() {
		var c AlertChannel
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &c.URL, &c.Secret, &c.CreatedAt, &c.LastSentAt, &c.LastError, &c.Recipients, &c.Rules); err != nil {
			return nil, err
		}
		if err := s.keys.openStrings(settingsScope, labelChannelURL, &c.URL, labelChannelSecret, &c.Secret); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteAlertChannel implements Store.
func (s *PostgresStore) DeleteAlertChannel(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM alert_channels WHERE id = $1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no alert channel %q", id))
	}
	return err
}

// SetAlertChannelRules implements Store.
func (s *PostgresStore) SetAlertChannelRules(ctx context.Context, id string, rules []string) error {
	tag, err := s.pool.Exec(ctx, "UPDATE alert_channels SET rules = $2 WHERE id = $1", id, rules)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no alert channel %q", id))
	}
	return err
}

// RecordAlertDelivery implements Store.
func (s *PostgresStore) RecordAlertDelivery(ctx context.Context, id string, at time.Time, sendErr string) error {
	_, err := s.pool.Exec(ctx, "UPDATE alert_channels SET last_sent_at = $2, last_error = $3 WHERE id = $1", id, at, clip(sendErr, 500))
	return err
}

// AlertRules implements Store: the rules switched on or off; any other
// rule is on.
func (s *PostgresStore) AlertRules(ctx context.Context) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, "SELECT rule, enabled FROM alert_rules")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var rule string
		var on bool
		if err := rows.Scan(&rule, &on); err != nil {
			return nil, err
		}
		out[rule] = on
	}
	return out, rows.Err()
}

// SetAlertRule implements Store.
func (s *PostgresStore) SetAlertRule(ctx context.Context, rule string, enabled bool) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO alert_rules (rule, enabled) VALUES ($1, $2)
		ON CONFLICT (rule) DO UPDATE SET enabled = EXCLUDED.enabled`, rule, enabled)
	return err
}

const alertColumns = `id, rule, key, subject, project, environment, service, node_id, message, firing, started_at, resolved_at`

func scanAlert(row pgx.Row) (Alert, error) {
	var a Alert
	err := row.Scan(&a.ID, &a.Rule, &a.Key, &a.Subject, &a.Project, &a.Environment, &a.Service, &a.NodeID, &a.Message,
		&a.Firing, &a.StartedAt, &a.ResolvedAt)
	return a, err
}

// FireAlert implements Store. If the rule already fires for the key, it
// returns that alert and created is false.
func (s *PostgresStore) FireAlert(ctx context.Context, a Alert, now time.Time) (Alert, bool, error) {
	a.Message = clip(a.Message, 2000)
	out, err := scanAlert(s.pool.QueryRow(ctx, `INSERT INTO alerts (rule, key, subject, project, environment, service, node_id, message, started_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (rule, key) WHERE firing DO NOTHING RETURNING `+alertColumns,
		a.Rule, a.Key, a.Subject, a.Project, a.Environment, a.Service, a.NodeID, a.Message, now))
	if errors.Is(err, pgx.ErrNoRows) {
		out, err = scanAlert(s.pool.QueryRow(ctx, "SELECT "+alertColumns+" FROM alerts WHERE rule = $1 AND key = $2 AND firing", a.Rule, a.Key))
		return out, false, err
	}
	return out, err == nil, err
}

// ResolveAlert implements Store; false if it was not firing.
func (s *PostgresStore) ResolveAlert(ctx context.Context, id int64, now time.Time) (Alert, bool, error) {
	a, err := scanAlert(s.pool.QueryRow(ctx, "UPDATE alerts SET firing = false, resolved_at = $2 WHERE id = $1 AND firing RETURNING "+alertColumns, id, now))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, false, nil
	}
	return a, err == nil, err
}

// ListAlerts implements Store: firing ones, then the rest, newest first.
func (s *PostgresStore) ListAlerts(ctx context.Context, firingOnly bool, limit int) ([]Alert, error) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, "SELECT "+alertColumns+" FROM alerts WHERE firing OR NOT $1 ORDER BY firing DESC, started_at DESC, id DESC LIMIT $2", firingOnly, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Alert{}
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PruneAlerts implements Store: resolved alerts older than before go.
func (s *PostgresStore) PruneAlerts(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM alerts WHERE NOT firing AND resolved_at < $1", before)
	return err
}
