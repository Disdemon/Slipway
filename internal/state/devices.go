package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// What a device can be told of.
const (
	WantAlerts    = "alerts"
	WantApprovals = "approvals"
	WantUpdates   = "updates"
)

// MaxDevices is how many devices one member can have.
const MaxDevices = 20

// Device is a browser or an installed DokForge that gets notifications; see
// docs/adr/0115-on-your-phone.md.
type Device struct {
	ID     string `json:"id"`
	UserID string `json:"-"`
	Name   string `json:"name"`
	// Endpoint is the device's address at its browser's push service. Who
	// has it and the keys can send to the device, so neither is shown.
	Endpoint string     `json:"-"`
	Keys     DeviceKeys `json:"-"`
	// Wants is what it is told of: alerts, approvals, updates.
	Wants     []string   `json:"wants"`
	CreatedAt time.Time  `json:"created_at"`
	SentAt    *time.Time `json:"sent_at,omitempty"`
	// Error is why the last message did not arrive.
	Error string `json:"error,omitempty"`
	// Gone says the browser gave up its address, so nothing arrives until
	// notifications are turned on there again.
	Gone bool `json:"gone,omitempty"`
}

// DeviceKeys are what messages to a device are encrypted with, in base64url.
type DeviceKeys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

// PushKey is the key pair push services know this DokForge by.
type PushKey struct{ Public, Private string }

const deviceCols = "id, user_id, name, endpoint, keys, wants, created_at, sent_at, error, gone"

func (s *PostgresStore) scanDevice(row pgx.CollectableRow) (Device, error) {
	var d Device
	var keys string
	if err := row.Scan(&d.ID, &d.UserID, &d.Name, &d.Endpoint, &keys, &d.Wants, &d.CreatedAt, &d.SentAt, &d.Error, &d.Gone); err != nil {
		return d, err
	}
	var err error
	if d.Endpoint, err = s.keys.openString(settingsScope, labelDeviceEndpoint, d.Endpoint); err != nil {
		return d, err
	}
	if keys, err = s.keys.openString(settingsScope, labelDeviceKeys, keys); err != nil {
		return d, err
	}
	return d, json.Unmarshal([]byte(keys), &d.Keys)
}

// ListDevices implements Store.
func (s *PostgresStore) ListDevices(ctx context.Context, userID string) ([]Device, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+deviceCols+" FROM devices WHERE $1 = '' OR user_id = $1 ORDER BY created_at, id", userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, s.scanDevice)
}

// SaveDevice implements Store.
func (s *PostgresStore) SaveDevice(ctx context.Context, d Device, replaces string) error {
	keys, err := json.Marshal(d.Keys)
	if err != nil {
		return err
	}
	endpoint, err := s.keys.sealString(settingsScope, labelDeviceEndpoint, d.Endpoint)
	if err != nil {
		return err
	}
	sealed, err := s.keys.sealString(settingsScope, labelDeviceKeys, string(keys))
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The member's row is the lock that keeps two from passing the limit.
		if _, err := tx.Exec(ctx, "SELECT 1 FROM users WHERE id = $1 FOR UPDATE", d.UserID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM devices WHERE id = $1 AND user_id = $2 AND id <> $3", replaces, d.UserID, d.ID); err != nil {
			return err
		}
		var others int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM devices WHERE user_id = $1 AND id <> $2", d.UserID, d.ID).Scan(&others); err != nil {
			return err
		}
		if others >= MaxDevices {
			return kindError(ErrInvalid, fmt.Errorf("you have %d devices already: remove one you no longer use", MaxDevices))
		}
		// Whoever signs in on a browser now is who it belongs to.
		_, err := tx.Exec(ctx, `INSERT INTO devices (id, user_id, name, endpoint, keys, wants, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (id) DO UPDATE SET user_id = EXCLUDED.user_id, name = EXCLUDED.name, endpoint = EXCLUDED.endpoint, keys = EXCLUDED.keys,
			  wants = EXCLUDED.wants, error = '', gone = false`,
			d.ID, d.UserID, d.Name, endpoint, sealed, d.Wants, d.CreatedAt)
		return err
	})
}

// SetDeviceWants implements Store.
func (s *PostgresStore) SetDeviceWants(ctx context.Context, userID, id string, wants []string) error {
	tag, err := s.pool.Exec(ctx, "UPDATE devices SET wants = $3 WHERE id = $1 AND user_id = $2", id, userID, wants)
	return deviceFound(tag.RowsAffected(), err)
}

// DeleteDevice implements Store.
func (s *PostgresStore) DeleteDevice(ctx context.Context, userID, id string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM devices WHERE id = $1 AND user_id = $2", id, userID)
	return deviceFound(tag.RowsAffected(), err)
}

func deviceFound(n int64, err error) error {
	if err == nil && n == 0 {
		return kindError(ErrNotFound, errors.New("you have no such device"))
	}
	return err
}

// RecordPush implements Store.
func (s *PostgresStore) RecordPush(ctx context.Context, id string, at time.Time, failed string, gone bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE devices SET sent_at = CASE WHEN $3 = '' THEN $2 ELSE sent_at END, error = $3, gone = $4 WHERE id = $1`,
		id, at, failed, gone)
	return err
}

// PushKey implements Store.
func (s *PostgresStore) PushKey(ctx context.Context, make func() (PushKey, error)) (PushKey, error) {
	read := func() (PushKey, error) {
		var k PushKey
		err := s.pool.QueryRow(ctx, "SELECT public_key, private_key FROM push_key").Scan(&k.Public, &k.Private)
		if err != nil {
			return k, err
		}
		k.Private, err = s.keys.openString(settingsScope, labelPushKey, k.Private)
		return k, err
	}
	k, err := read()
	if !errors.Is(err, pgx.ErrNoRows) {
		return k, err
	}
	if k, err = make(); err != nil {
		return k, err
	}
	sealed, err := s.keys.sealString(settingsScope, labelPushKey, k.Private)
	if err != nil {
		return k, err
	}
	// Two may ask at once: both get the one that was first.
	if _, err := s.pool.Exec(ctx, "INSERT INTO push_key (public_key, private_key) VALUES ($1, $2) ON CONFLICT DO NOTHING", k.Public, sealed); err != nil {
		return k, err
	}
	return read()
}

// Wanted is whether the device is told of this.
func (d Device) Wanted(what string) bool { return slices.Contains(d.Wants, what) }
