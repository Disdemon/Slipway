package state

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/imageauth"
)

// MaxRegistryLogins bounds the saved registry sign-ins.
const MaxRegistryLogins = 100

// RegistryLogin is a saved sign-in for the registry of private images. See
// docs/adr/0071-registry-sign-ins.md.
type RegistryLogin struct {
	ID string `json:"id"`
	// Address is the images it is for: a registry such as ghcr.io, or a part
	// of one such as ghcr.io/acme.
	Address   string    `json:"address"`
	Username  string    `json:"username"`
	Password  string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt is when the password was last saved.
	UpdatedAt time.Time `json:"updated_at"`
}

// Login is the sign-in as pulls use it.
func (l RegistryLogin) Login() imageauth.Login {
	return imageauth.Login{Address: l.Address, Username: l.Username, Password: l.Password}
}

// Normalized checks a sign-in.
func (l RegistryLogin) Normalized() (RegistryLogin, error) {
	var err error
	if l.Address, err = imageauth.Address(l.Address); err != nil {
		return l, err
	}
	l.Username, l.Password = strings.TrimSpace(l.Username), strings.TrimSpace(l.Password)
	switch {
	case l.Username == "":
		return l, errors.New("the user name is needed")
	case len(l.Username) > 255 || strings.ContainsAny(l.Username, ":\r\n\t\x00"):
		return l, errors.New("the user name must be under 256 characters, without a colon")
	case l.Password == "":
		return l, errors.New("the password or access token is needed")
	case len(l.Password) > 16<<10 || strings.Contains(l.Password, "\x00"):
		return l, errors.New("the password is too long")
	}
	return l, nil
}

// SaveRegistryLogin implements Store.
func (s *PostgresStore) SaveRegistryLogin(ctx context.Context, l RegistryLogin, now time.Time) (RegistryLogin, error) {
	l, err := l.Normalized()
	if err != nil {
		return l, kindError(ErrInvalid, err)
	}
	sealed := l.Password
	if err := s.keys.sealStrings(settingsScope, labelRegistryPassword, &sealed); err != nil {
		return l, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE registry_logins IN EXCLUSIVE MODE"); err != nil {
			return err
		}
		var others int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM registry_logins WHERE address <> $1", l.Address).Scan(&others); err != nil {
			return err
		}
		if others >= MaxRegistryLogins {
			return kindError(ErrConflict, fmt.Errorf("there are already %d registry sign-ins", others))
		}
		return tx.QueryRow(ctx, `INSERT INTO registry_logins (id, address, username, password, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $5)
			ON CONFLICT (address) DO UPDATE SET username = excluded.username, password = excluded.password, updated_at = excluded.updated_at
			RETURNING id, created_at, updated_at`, newID("reg"), l.Address, l.Username, sealed, now).Scan(&l.ID, &l.CreatedAt, &l.UpdatedAt)
	})
	return l, err
}

// RegistryLogins implements Store.
func (s *PostgresStore) RegistryLogins(ctx context.Context) ([]RegistryLogin, error) {
	rows, err := s.pool.Query(ctx, "SELECT id, address, username, password, created_at, updated_at FROM registry_logins ORDER BY address")
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (RegistryLogin, error) {
		var l RegistryLogin
		err := r.Scan(&l.ID, &l.Address, &l.Username, &l.Password, &l.CreatedAt, &l.UpdatedAt)
		return l, err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Password, err = s.keys.openString(settingsScope, labelRegistryPassword, out[i].Password); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// DeleteRegistryLogin implements Store.
func (s *PostgresStore) DeleteRegistryLogin(ctx context.Context, id string) (address string, err error) {
	err = s.pool.QueryRow(ctx, "DELETE FROM registry_logins WHERE id = $1 RETURNING address", id).Scan(&address)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", kindError(ErrNotFound, fmt.Errorf("no registry sign-in %s", id))
	}
	return address, err
}
