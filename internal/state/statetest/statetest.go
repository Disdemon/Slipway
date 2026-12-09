// Package statetest gives tests in other packages a migrated Postgres store.
// Their TestMain must call pgtest.Main.
package statetest

import (
	"context"
	"testing"

	"github.com/Disdemon/Slipway/internal/pgtest"
	"github.com/Disdemon/Slipway/internal/state"
)

// Open returns a store on a fresh database with every migration applied.
func Open(t testing.TB) *state.PostgresStore {
	t.Helper()
	ctx := context.Background()
	s, err := state.Open(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	m, err := state.NewMigrator(s.Pool())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}
