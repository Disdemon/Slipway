package state

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Brand is the name and look a team gives its dashboard; see
// docs/adr/0096-name-and-logo.md. What is empty is DokForge's own.
type Brand struct {
	Name string `json:"name,omitempty"`
	// Look and Accent are for members who have not chosen theirs.
	Look   string `json:"look,omitempty"`
	Accent string `json:"accent,omitempty"`
	// Logo names the logo's content, and changes with it.
	Logo string `json:"logo,omitempty"`
}

// BrandLogo is a logo's image.
type BrandLogo struct {
	Type string
	Data []byte
}

// Brand implements Store.
func (s *PostgresStore) Brand(ctx context.Context) (Brand, error) {
	var b Brand
	var sum []byte
	err := s.pool.QueryRow(ctx, "SELECT name, look, accent, sha256(logo) FROM brand").Scan(&b.Name, &b.Look, &b.Accent, &sum)
	if errors.Is(err, pgx.ErrNoRows) {
		return Brand{}, nil
	}
	if len(sum) >= 8 {
		b.Logo = hex.EncodeToString(sum[:8])
	}
	return b, err
}

// SetBrand implements Store.
func (s *PostgresStore) SetBrand(ctx context.Context, b Brand, now time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO brand (name, look, accent, updated_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (singleton) DO UPDATE SET name = $1, look = $2, accent = $3, updated_at = $4`, b.Name, b.Look, b.Accent, now)
	return err
}

// BrandLogo implements Store.
func (s *PostgresStore) BrandLogo(ctx context.Context) (BrandLogo, error) {
	var l BrandLogo
	err := s.pool.QueryRow(ctx, "SELECT logo_type, logo FROM brand WHERE logo IS NOT NULL").Scan(&l.Type, &l.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, kindError(ErrNotFound, errors.New("there is no logo"))
	}
	return l, err
}

// SetBrandLogo implements Store.
func (s *PostgresStore) SetBrandLogo(ctx context.Context, l BrandLogo, now time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO brand (logo, logo_type, updated_at) VALUES ($1, $2, $3)
		ON CONFLICT (singleton) DO UPDATE SET logo = $1, logo_type = $2, updated_at = $3`, l.Data, l.Type, now)
	return err
}
