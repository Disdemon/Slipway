package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The dashboard's own domains. See docs/adr/0133-the-dashboards-own-address.md.

// MaxPanelAddresses is how many domains the dashboard may have besides the one
// it was installed with.
const MaxPanelAddresses = 5

// PanelAddress is a domain that leads to the dashboard, besides the one it was
// installed with.
type PanelAddress struct {
	Domain string
	// Main is set on the one that links, webhooks and sign-ins use, and
	// WantsMain on those that become it once they work.
	Main      bool
	WantsMain bool
	CreatedAt time.Time
}

// PanelAddresses implements Store, oldest first.
func (s *PostgresStore) PanelAddresses(ctx context.Context) ([]PanelAddress, error) {
	rows, err := s.pool.Query(ctx, "SELECT domain, main, wants_main, created_at FROM panel_addresses ORDER BY created_at, domain")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PanelAddress, error) {
		var a PanelAddress
		return a, row.Scan(&a.Domain, &a.Main, &a.WantsMain, &a.CreatedAt)
	})
}

// AddPanelAddress implements Store. A domain that a service or a status page
// has is refused. One the dashboard has already is no error.
func (s *PostgresStore) AddPanelAddress(ctx context.Context, domain string, now time.Time) error {
	if err := validateDomain(domain); err != nil {
		return kindError(ErrInvalid, err)
	}
	// Services take their domains under the same lock.
	return s.placementTx(ctx, func(tx pgx.Tx) error {
		var has, service, page bool
		var n int
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM panel_addresses WHERE domain = $1), (SELECT count(*) FROM panel_addresses),
			   EXISTS (SELECT 1 FROM service_domains WHERE host = $1), EXISTS (SELECT 1 FROM status_pages WHERE lower(domain) = $1)`,
			domain).Scan(&has, &n, &service, &page); err != nil {
			return err
		}
		switch {
		case has:
			return nil
		case service:
			return kindError(ErrConflict, fmt.Errorf("%s leads to one of your services; take it off that first", domain))
		case page:
			return kindError(ErrConflict, fmt.Errorf("%s is a status page's domain; take it off that first", domain))
		case n >= MaxPanelAddresses:
			return kindError(ErrInvalid, fmt.Errorf("the dashboard has at most %d domains of yours; remove one first", MaxPanelAddresses))
		}
		_, err := tx.Exec(ctx, "INSERT INTO panel_addresses (domain, created_at) VALUES ($1, $2)", domain, now)
		return err
	})
}

// SetMainPanelAddress implements Store: links, webhooks and sign-ins use the
// domain from now on, or with "" the address DokForge was installed with. None
// takes over by itself after that, except ones that are added later.
func (s *PostgresStore) SetMainPanelAddress(ctx context.Context, domain string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return setMainPanelAddress(ctx, tx, domain) })
}

// PromotePanelAddress implements Store. Somebody may have chosen another main
// address while this one was looked at: that choice stands.
func (s *PostgresStore) PromotePanelAddress(ctx context.Context, domain string) (bool, error) {
	waits := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, "SELECT wants_main FROM panel_addresses WHERE domain = $1 FOR UPDATE", domain).Scan(&waits)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !waits {
			return nil
		}
		if err != nil {
			return err
		}
		return setMainPanelAddress(ctx, tx, domain)
	})
	return waits && err == nil, err
}

func setMainPanelAddress(ctx context.Context, tx pgx.Tx, domain string) error {
	// The index allows one at any moment, so the old one goes first.
	if _, err := tx.Exec(ctx, "UPDATE panel_addresses SET main = false, wants_main = false WHERE domain <> $1", domain); err != nil || domain == "" {
		return err
	}
	tag, err := tx.Exec(ctx, "UPDATE panel_addresses SET main = true, wants_main = false WHERE domain = $1", domain)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, errors.New("the dashboard has no such domain"))
	}
	return err
}

// DeletePanelAddress implements Store.
func (s *PostgresStore) DeletePanelAddress(ctx context.Context, domain string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM panel_addresses WHERE domain = $1", domain)
	if err == nil && tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, errors.New("the dashboard has no such domain"))
	}
	return err
}
