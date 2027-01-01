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
	// ChannelTelegram sends through a Telegram bot; see
	// docs/adr/0054-telegram-and-alert-thresholds.md.
	ChannelTelegram ChannelKind = "telegram"
	// These are in docs/adr/0082-more-alert-channels.md. Teams, Google Chat
	// and Mattermost, or Rocket.Chat, take a webhook URL; the others a key.
	ChannelTeams      ChannelKind = "teams"
	ChannelGoogleChat ChannelKind = "googlechat"
	ChannelMattermost ChannelKind = "mattermost"
	ChannelNtfy       ChannelKind = "ntfy"
	ChannelGotify     ChannelKind = "gotify"
	ChannelPushover   ChannelKind = "pushover"
	ChannelPagerDuty  ChannelKind = "pagerduty"
)

// AlertChannel is a place alerts are sent to.
type AlertChannel struct {
	ID   string      `json:"id"`
	Kind ChannelKind `json:"kind"`
	Name string      `json:"name"`
	// URL holds a Discord or Slack webhook's token, so the API shows it
	// shortened. Email channels have none.
	URL string `json:"-"`
	// ChatID is the chat a Telegram channel's bot writes to.
	ChatID string `json:"chat_id,omitempty"`
	// Recipients are an email channel's addresses.
	Recipients []string `json:"recipients,omitempty"`
	// Rules are the rules the channel gets; nil is every rule.
	Rules []string `json:"rules"`
	// Secret signs a webhook's body, and the API shows it once, when the
	// channel is made. Other channels keep their token or key here, which
	// the API never shows.
	Secret     string     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSentAt *time.Time `json:"last_sent_at,omitempty"`
	LastError  string     `json:"last_error,omitempty"`
}

// MaxAlertChannels caps the channels there can be.
const MaxAlertChannels = 20

// AlertRuleSetting is what was changed for a built-in rule, for everyone or
// for one project. A nil field keeps the value it would have had.
type AlertRuleSetting struct {
	Rule string
	// Enabled switches the rule. A project can only switch one off.
	Enabled *bool
	// Threshold is in the rule's own unit, such as percent.
	Threshold *int
	// ForSeconds is how long the condition must hold.
	ForSeconds *int
}

// Empty says whether the setting changes nothing.
func (s AlertRuleSetting) Empty() bool {
	return s.Enabled == nil && s.Threshold == nil && s.ForSeconds == nil
}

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
		_, err := tx.Exec(ctx, `INSERT INTO alert_channels (id, kind, name, url, secret, created_at, recipients, rules, chat_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			c.ID, c.Kind, c.Name, url, secret, c.CreatedAt, c.Recipients, c.Rules, c.ChatID)
		return err
	})
	return c, err
}

// ListAlertChannels implements Store.
func (s *PostgresStore) ListAlertChannels(ctx context.Context) ([]AlertChannel, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, kind, name, url, secret, created_at, last_sent_at, last_error, recipients, rules, chat_id
		FROM alert_channels ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AlertChannel{}
	for rows.Next() {
		var c AlertChannel
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &c.URL, &c.Secret, &c.CreatedAt, &c.LastSentAt, &c.LastError, &c.Recipients, &c.Rules, &c.ChatID); err != nil {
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

// AlertRules implements Store: what was changed for everyone, by rule.
func (s *PostgresStore) AlertRules(ctx context.Context) (map[string]AlertRuleSetting, error) {
	rows, err := s.pool.Query(ctx, "SELECT rule, enabled, threshold, for_seconds FROM alert_rules")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]AlertRuleSetting{}
	for rows.Next() {
		var r AlertRuleSetting
		if err := rows.Scan(&r.Rule, &r.Enabled, &r.Threshold, &r.ForSeconds); err != nil {
			return nil, err
		}
		out[r.Rule] = r
	}
	return out, rows.Err()
}

// SetAlertRule implements Store: it replaces what was changed for a rule.
// An empty setting forgets it.
func (s *PostgresStore) SetAlertRule(ctx context.Context, r AlertRuleSetting) error {
	if r.Empty() {
		_, err := s.pool.Exec(ctx, "DELETE FROM alert_rules WHERE rule = $1", r.Rule)
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO alert_rules (rule, enabled, threshold, for_seconds)
		VALUES ($1, COALESCE($2::boolean, true), $3, $4)
		ON CONFLICT (rule) DO UPDATE SET enabled = EXCLUDED.enabled, threshold = EXCLUDED.threshold,
			for_seconds = EXCLUDED.for_seconds`, r.Rule, r.Enabled, r.Threshold, r.ForSeconds)
	return err
}

// ProjectAlertRules implements Store: what projects changed, by project
// name and then rule. An empty project means every project.
func (s *PostgresStore) ProjectAlertRules(ctx context.Context, project string) (map[string]map[string]AlertRuleSetting, error) {
	rows, err := s.pool.Query(ctx, `SELECT p.name, r.rule, r.enabled, r.threshold, r.for_seconds
		FROM project_alert_rules r JOIN projects p ON p.id = r.project_id
		WHERE $1 = '' OR p.name = $1`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]AlertRuleSetting{}
	for rows.Next() {
		var name string
		var r AlertRuleSetting
		if err := rows.Scan(&name, &r.Rule, &r.Enabled, &r.Threshold, &r.ForSeconds); err != nil {
			return nil, err
		}
		if out[name] == nil {
			out[name] = map[string]AlertRuleSetting{}
		}
		out[name][r.Rule] = r
	}
	return out, rows.Err()
}

// SetProjectAlertRule implements Store: it replaces what a project changed
// for a rule. An empty setting forgets it.
func (s *PostgresStore) SetProjectAlertRule(ctx context.Context, project string, r AlertRuleSetting) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, "SELECT id FROM projects WHERE name = $1 FOR SHARE", project).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("project %s does not exist", project))
		}
		if err != nil {
			return err
		}
		if r.Empty() {
			_, err = tx.Exec(ctx, "DELETE FROM project_alert_rules WHERE project_id = $1 AND rule = $2", id, r.Rule)
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO project_alert_rules (project_id, rule, enabled, threshold, for_seconds)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (project_id, rule) DO UPDATE SET enabled = EXCLUDED.enabled, threshold = EXCLUDED.threshold,
				for_seconds = EXCLUDED.for_seconds`, id, r.Rule, r.Enabled, r.Threshold, r.ForSeconds)
		return err
	})
}

const alertColumns = `id, rule, key, subject, project, environment, service, node_id, message, firing, started_at, resolved_at`

func scanAlert(row pgx.Row) (Alert, error) {
	var a Alert
	err := row.Scan(&a.ID, &a.Rule, &a.Key, &a.Subject, &a.Project, &a.Environment, &a.Service, &a.NodeID, &a.Message,
		&a.Firing, &a.StartedAt, &a.ResolvedAt)
	return a, err
}

// FireAlert implements Store. If the rule already fires for the key, it
// returns that alert and created is false. The messages are queued with it,
// so that none is lost when slipd stops right after.
func (s *PostgresStore) FireAlert(ctx context.Context, a Alert, now time.Time, to ...AlertTarget) (Alert, bool, error) {
	a.Message = clip(a.Message, 2000)
	var out Alert
	created := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = scanAlert(tx.QueryRow(ctx, `INSERT INTO alerts (rule, key, subject, project, environment, service, node_id, message, started_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (rule, key) WHERE firing DO NOTHING RETURNING `+alertColumns,
			a.Rule, a.Key, a.Subject, a.Project, a.Environment, a.Service, a.NodeID, a.Message, now))
		if errors.Is(err, pgx.ErrNoRows) {
			out, err = scanAlert(tx.QueryRow(ctx, "SELECT "+alertColumns+" FROM alerts WHERE rule = $1 AND key = $2 AND firing", a.Rule, a.Key))
			return err
		}
		if err != nil {
			return err
		}
		created = true
		return queueAlert(ctx, tx, out.ID, true, to, now.Add(AlertHold))
	})
	return out, created && err == nil, err
}

// ResolveAlert implements Store; false if it was not firing.
func (s *PostgresStore) ResolveAlert(ctx context.Context, id int64, now time.Time, to ...AlertTarget) (Alert, bool, error) {
	var a Alert
	ok := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		a, err = scanAlert(tx.QueryRow(ctx, "UPDATE alerts SET firing = false, resolved_at = $2 WHERE id = $1 AND firing RETURNING "+alertColumns, id, now))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ok = true
		if _, err := tx.Exec(ctx, "UPDATE alert_deliveries SET next_at = NULL WHERE alert_id = $1 AND next_at IS NOT NULL", id); err != nil {
			return err
		}
		return queueAlert(ctx, tx, id, false, to, now)
	})
	return a, ok && err == nil, err
}

// ListAlerts implements Store: firing ones, then the rest, newest first.
func (s *PostgresStore) ListAlerts(ctx context.Context, firingOnly bool, projects []string, limit int) ([]Alert, error) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, "SELECT "+alertColumns+` FROM alerts WHERE (firing OR NOT $1)
		AND ($2::text[] IS NULL OR project = '' OR project = ANY($2))
		ORDER BY firing DESC, started_at DESC, id DESC LIMIT $3`, firingOnly, projects, limit)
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

// PruneAlerts implements Store: resolved alerts older than before go, and
// with them who read them.
func (s *PostgresStore) PruneAlerts(ctx context.Context, before time.Time) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM alerts WHERE NOT firing AND resolved_at < $1", before); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM inbox_read r WHERE item LIKE 'alert:%'
		AND NOT EXISTS (SELECT 1 FROM alerts a WHERE 'alert:' || a.id = r.item)`)
	return err
}
