package state

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/seal"
)

// Who an audit entry's actor is.
const (
	ActorUser      = "user"      // a person signed in to the dashboard
	ActorToken     = "token"     // an API token
	ActorAnonymous = "anonymous" // someone not signed in, such as a failed sign-in
	ActorSystem    = "system"    // slipd itself
	ActorAI        = "ai"        // the AI, acting for the person named ai:<email>, or for a policy
)

// AuditEntry is one entry of the audit log (ADR-028).
type AuditEntry struct {
	Seq       int64     `json:"seq"`
	At        time.Time `json:"at"`
	ActorKind string    `json:"actor_kind"`
	ActorID   string    `json:"actor_id,omitempty"`
	// Actor is the user's email, or "slipd".
	Actor string `json:"actor"`
	// Token is the name of the API token used.
	Token     string `json:"token,omitempty"`
	Address   string `json:"address,omitempty"`
	UserAgent string `json:"user_agent,omitempty"`
	// Action is what was done, such as service.env.set.
	Action      string `json:"action"`
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Target is what it was done to within the project, such as a service.
	Target string `json:"target,omitempty"`
	// Status is the HTTP status of the request; 0 for slipd's own actions.
	Status int `json:"status,omitempty"`
	// Details are what changed, with secret values left out.
	Details json.RawMessage `json:"details,omitempty"`
	Hash    string          `json:"hash"`
}

// AuditFilter picks entries of the audit log, newest first.
type AuditFilter struct {
	// Actor matches part of the actor or token name, case ignored.
	Actor string
	// Action is an action, or a prefix of actions ending in "." (service.).
	Action  string
	Project string
	Since   time.Time
	Until   time.Time
	// Before lists the entries older than this one, for the next page.
	Before int64
	Limit  int
}

// AuditCheck is the outcome of checking the audit log's hash chain.
type AuditCheck struct {
	OK bool `json:"ok"`
	// Checked is how many entries were checked, from From to Head.
	Checked int64 `json:"checked"`
	From    int64 `json:"from"`
	Head    int64 `json:"head"`
	// BrokenAt is the first entry that is missing or does not check out.
	BrokenAt int64  `json:"broken_at,omitempty"`
	Problem  string `json:"problem,omitempty"`
}

// DefaultAuditRetentionDays is how long entries are kept unless the owner
// changes it.
const DefaultAuditRetentionDays = 365

// ValidAuditRetention reports whether days is a retention the store takes:
// 0 (forever) or 7 to 3650 days.
func ValidAuditRetention(days int) bool { return days == 0 || (days >= 7 && days <= 3650) }

// auditDigest is an entry's hash: the MAC, under the audit key, of the hash
// before it and the entry's fields.
func auditDigest(b *seal.Box, prev []byte, e AuditEntry) []byte {
	fields, _ := json.Marshal(struct {
		Seq         int64           `json:"seq"`
		At          string          `json:"at"`
		ActorKind   string          `json:"actor_kind"`
		ActorID     string          `json:"actor_id"`
		Actor       string          `json:"actor"`
		Token       string          `json:"token"`
		Address     string          `json:"address"`
		UserAgent   string          `json:"user_agent"`
		Action      string          `json:"action"`
		Project     string          `json:"project"`
		Environment string          `json:"environment"`
		Target      string          `json:"target"`
		Status      int             `json:"status"`
		Details     json.RawMessage `json:"details"`
	}{e.Seq, e.At.UTC().Format(time.RFC3339Nano), e.ActorKind, e.ActorID, e.Actor, e.Token, e.Address, e.UserAgent,
		e.Action, e.Project, e.Environment, e.Target, e.Status, e.Details})
	return b.MAC(append(append([]byte{}, prev...), fields...))
}

// AppendAudit implements Store.
func (s *PostgresStore) AppendAudit(ctx context.Context, e AuditEntry) (AuditEntry, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		e, err = s.appendAudit(ctx, tx, e)
		return err
	})
	return e, err
}

// storable returns s as Postgres can store it: bytes that are not UTF-8, and
// NUL, become the replacement character, which shows that something was there.
func storable(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", "\ufffd"), "\ufffd")
}

func (s *PostgresStore) appendAudit(ctx context.Context, tx pgx.Tx, e AuditEntry) (AuditEntry, error) {
	b, err := s.keys.box(auditScope)
	if err != nil {
		return e, err
	}
	if e.Action == "" {
		return e, kindError(ErrInvalid, errors.New("an audit entry needs an action"))
	}
	if e.ActorKind == "" {
		e.ActorKind, e.Actor = ActorSystem, "slipd"
	}
	e.At = e.At.UTC().Truncate(time.Microsecond)
	// One byte Postgres does not take, as in a User-Agent, would lose the whole
	// entry, and what it is about has been done.
	for _, f := range []*string{&e.ActorKind, &e.ActorID, &e.Actor, &e.Token, &e.Address, &e.UserAgent, &e.Action, &e.Project, &e.Environment, &e.Target} {
		*f = storable(*f)
	}
	e.Actor, e.Token, e.Address, e.UserAgent = clip(e.Actor, 320), clip(e.Token, 100), clip(e.Address, 100), clip(e.UserAgent, 300)
	var details bytes.Buffer
	if len(e.Details) == 0 || json.Compact(&details, e.Details) != nil || details.Len() > 64<<10 {
		details.Reset()
		details.WriteString("{}")
	}
	e.Details = details.Bytes()

	var prev []byte
	if err := tx.QueryRow(ctx, "SELECT head_seq, head_hash FROM audit_chain FOR UPDATE").Scan(&e.Seq, &prev); err != nil {
		return e, err
	}
	e.Seq++
	hash := auditDigest(b, prev, e)
	if _, err := tx.Exec(ctx, `INSERT INTO audit_log (seq, at, actor_kind, actor_id, actor, token, address, user_agent, action,
		project, environment, target, status, details, prev_hash, hash) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		e.Seq, e.At, e.ActorKind, e.ActorID, e.Actor, e.Token, e.Address, e.UserAgent, e.Action,
		e.Project, e.Environment, e.Target, e.Status, string(e.Details), prev, hash); err != nil {
		return e, err
	}
	if _, err := tx.Exec(ctx, "UPDATE audit_chain SET head_seq = $1, head_hash = $2", e.Seq, hash); err != nil {
		return e, err
	}
	e.Hash = hex.EncodeToString(hash)
	return e, nil
}

const auditCols = `seq, at, actor_kind, actor_id, actor, token, address, user_agent, action, project, environment, target, status, details, prev_hash, hash`

func scanAudit(row pgx.Row) (e AuditEntry, prev, hash []byte, err error) {
	var details string
	err = row.Scan(&e.Seq, &e.At, &e.ActorKind, &e.ActorID, &e.Actor, &e.Token, &e.Address, &e.UserAgent, &e.Action,
		&e.Project, &e.Environment, &e.Target, &e.Status, &details, &prev, &hash)
	e.At = e.At.UTC()
	e.Details = json.RawMessage(details)
	e.Hash = hex.EncodeToString(hash)
	return e, prev, hash, err
}

// MaxAuditPage is the most entries ListAudit returns at once.
const MaxAuditPage = 1000

// ListAudit implements Store.
func (s *PostgresStore) ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error) {
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.Actor != "" {
		add(`(strpos(lower(actor), lower($%[1]d)) > 0 OR strpos(lower(token), lower($%[1]d)) > 0)`, f.Actor)
	}
	switch {
	case strings.HasSuffix(f.Action, "."):
		add(`starts_with(action, $%d)`, f.Action)
	case f.Action != "":
		add(`action = $%d`, f.Action)
	}
	if f.Project != "" {
		add(`project = $%d`, f.Project)
	}
	if !f.Since.IsZero() {
		add(`at >= $%d`, f.Since)
	}
	if !f.Until.IsZero() {
		add(`at < $%d`, f.Until)
	}
	if f.Before > 0 {
		add(`seq < $%d`, f.Before)
	}
	if f.Limit <= 0 || f.Limit > MaxAuditPage {
		f.Limit = MaxAuditPage
	}
	q := "SELECT " + auditCols + " FROM audit_log"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, f.Limit)
	q += fmt.Sprintf(" ORDER BY seq DESC LIMIT $%d", len(args))
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		e, _, _, err := scanAudit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// VerifyAudit implements Store.
func (s *PostgresStore) VerifyAudit(ctx context.Context) (AuditCheck, error) {
	b, err := s.keys.box(auditScope)
	if err != nil {
		return AuditCheck{}, err
	}
	var c AuditCheck
	// One snapshot: entries appended meanwhile are past the head read here.
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var headHash, prev []byte
		if err := tx.QueryRow(ctx, "SELECT head_seq, head_hash, start_seq, start_hash FROM audit_chain").
			Scan(&c.Head, &headHash, &c.From, &prev); err != nil {
			return err
		}
		c.From++
		next := c.From
		broken := func(seq int64, problem string, args ...any) error {
			c.BrokenAt, c.Problem = seq, fmt.Sprintf(problem, args...)
			return nil
		}
		for {
			rows, err := tx.Query(ctx, "SELECT "+auditCols+" FROM audit_log WHERE seq >= $1 ORDER BY seq LIMIT 1000", next)
			if err != nil {
				return err
			}
			n := 0
			for rows.Next() {
				e, prevHash, hash, err := scanAudit(rows)
				if err != nil {
					rows.Close()
					return err
				}
				n++
				switch {
				case e.Seq != next:
					rows.Close()
					return broken(next, "entry %d is missing", next)
				case !hmac.Equal(prevHash, prev):
					rows.Close()
					return broken(e.Seq, "entry %d does not follow entry %d", e.Seq, e.Seq-1)
				case !hmac.Equal(auditDigest(b, prevHash, e), hash):
					rows.Close()
					return broken(e.Seq, "entry %d was changed", e.Seq)
				}
				prev, next = hash, next+1
				c.Checked++
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if n == 0 {
				break
			}
		}
		last := next - 1
		switch {
		case last < c.Head:
			return broken(last+1, "entries %d to %d are missing", last+1, c.Head)
		case last > c.Head:
			return broken(c.Head+1, "entry %d was added outside the log", c.Head+1)
		case last >= c.From && !hmac.Equal(prev, headHash):
			return broken(last, "entry %d is not the one the log ends with", last)
		}
		c.OK = true
		return nil
	})
	return c, err
}

// AuditRetention implements Store.
func (s *PostgresStore) AuditRetention(ctx context.Context) (int, error) {
	var days int
	err := s.pool.QueryRow(ctx, "SELECT retention_days FROM audit_chain").Scan(&days)
	return days, err
}

// SetAuditRetention implements Store.
func (s *PostgresStore) SetAuditRetention(ctx context.Context, days int) error {
	if !ValidAuditRetention(days) {
		return kindError(ErrInvalid, fmt.Errorf("keep audit entries for 7 to 3650 days, or 0 for good; not %d", days))
	}
	_, err := s.pool.Exec(ctx, "UPDATE audit_chain SET retention_days = $1", days)
	return err
}

// PruneAudit implements Store. The chain then starts from the last entry
// pruned, and an audit.prune entry says what went.
func (s *PostgresStore) PruneAudit(ctx context.Context, now time.Time) (int64, error) {
	var pruned int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var days int
		if err := tx.QueryRow(ctx, "SELECT retention_days FROM audit_chain FOR UPDATE").Scan(&days); err != nil || days == 0 {
			return err
		}
		before := now.Add(-time.Duration(days) * 24 * time.Hour)
		var through int64
		var hash []byte
		err := tx.QueryRow(ctx, "SELECT seq, hash FROM audit_log WHERE at < $1 ORDER BY seq DESC LIMIT 1", before).Scan(&through, &hash)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT set_config('slipway.audit_prune', 'on', true)"); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "DELETE FROM audit_log WHERE seq <= $1", through)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT set_config('slipway.audit_prune', 'off', true)"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE audit_chain SET start_seq = $1, start_hash = $2", through, hash); err != nil {
			return err
		}
		pruned = tag.RowsAffected()
		details, _ := json.Marshal(map[string]any{"entries": pruned, "through": through, "retention_days": days})
		_, err = s.appendAudit(ctx, tx, AuditEntry{At: now, Action: "audit.prune", Details: details})
		return err
	})
	return pruned, err
}
