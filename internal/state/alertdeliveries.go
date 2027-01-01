package state

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Telling channels and devices of alerts until they have heard: see
// docs/adr/0130-alerts-that-arrive.md.

// AlertHold is how long a new alert's messages wait for ReleaseAlert, which
// says whether the AI looks into it. They go out without it after that, so
// that a slipd stopped in between tells of the alert all the same.
const AlertHold = 30 * time.Second

// AlertTarget is who is told of an alert: a channel or a member's device, by
// its ID.
type AlertTarget struct {
	Channel string
	Device  string
}

// ID is the channel's or the device's.
func (t AlertTarget) ID() string { return t.Channel + t.Device }

// AlertDelivery is an alert's message that one target is still to get.
type AlertDelivery struct {
	ID       int64
	Target   AlertTarget
	Attempts int
	// Alert is as the message tells it: Firing is false in the one that says
	// it is over.
	Alert Alert
	// Unannounced is set when an alert is over and the target never got the
	// message that it fired; Again when it fires once more by now.
	Unannounced, Again bool
}

// queueAlert has the targets told of an alert at a time. One that was removed
// meanwhile is left out.
func queueAlert(ctx context.Context, tx pgx.Tx, alertID int64, firing bool, to []AlertTarget, at time.Time) error {
	channels, devices := []string{}, []string{}
	for _, t := range to {
		if t.Channel != "" {
			channels = append(channels, t.Channel)
		} else {
			devices = append(devices, t.Device)
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO alert_deliveries (alert_id, channel_id, device_id, firing, next_at)
		SELECT $1::bigint, id, NULL, $2::boolean, $3::timestamptz FROM alert_channels WHERE id = ANY($4)
		UNION ALL SELECT $1::bigint, NULL, id, $2::boolean, $3::timestamptz FROM devices WHERE id = ANY($5)`, alertID, firing, at, channels, devices)
	return err
}

// ReleaseAlert implements Store.
func (s *PostgresStore) ReleaseAlert(ctx context.Context, id int64, investigating bool, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE alert_deliveries SET investigating = $2, next_at = least(next_at, $3)
		WHERE alert_id = $1 AND firing AND attempts = 0 AND next_at IS NOT NULL`, id, investigating, now)
	return err
}

// maxDue is how many deliveries one look for them takes.
const maxDue = 500

// DueAlerts implements Store.
func (s *PostgresStore) DueAlerts(ctx context.Context, busy []string, now time.Time) ([]AlertDelivery, error) {
	if busy == nil {
		busy = []string{}
	}
	// That an alert fires is no news once it is over.
	rows, err := s.pool.Query(ctx, `SELECT d.id, coalesce(d.channel_id, ''), coalesce(d.device_id, ''), d.attempts, d.firing, d.investigating,
		NOT d.firing AND EXISTS (SELECT 1 FROM alert_deliveries f WHERE f.alert_id = d.alert_id AND f.firing AND f.sent_at IS NULL
			AND f.channel_id IS NOT DISTINCT FROM d.channel_id AND f.device_id IS NOT DISTINCT FROM d.device_id),
		NOT d.firing AND EXISTS (SELECT 1 FROM alerts n WHERE n.rule = a.rule AND n.key = a.key AND n.firing),
		a.id, a.rule, a.key, a.subject, a.project, a.environment, a.service, a.node_id, a.message, a.started_at, a.resolved_at
		FROM alert_deliveries d JOIN alerts a ON a.id = d.alert_id
		WHERE d.next_at <= $1 AND (a.firing OR NOT d.firing) AND NOT coalesce(d.channel_id, d.device_id) = ANY($2)
		ORDER BY d.id LIMIT $3`, now, busy, maxDue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AlertDelivery, error) {
		var d AlertDelivery
		a := &d.Alert
		err := row.Scan(&d.ID, &d.Target.Channel, &d.Target.Device, &d.Attempts, &a.Firing, &a.Investigating, &d.Unannounced, &d.Again,
			&a.ID, &a.Rule, &a.Key, &a.Subject, &a.Project, &a.Environment, &a.Service, &a.NodeID, &a.Message, &a.StartedAt, &a.ResolvedAt)
		return d, err
	})
}

// AlertArrived implements Store.
func (s *PostgresStore) AlertArrived(ctx context.Context, delivery int64, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE alert_deliveries SET attempts = attempts + 1, sent_at = $2, next_at = NULL, error = '' WHERE id = $1`, delivery, now)
	return err
}

// AlertFailed implements Store.
func (s *PostgresStore) AlertFailed(ctx context.Context, delivery int64, reason string, next *time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE alert_deliveries SET attempts = attempts + 1, next_at = $2, error = $3 WHERE id = $1`, delivery, next, clip(reason, 500))
	return err
}
