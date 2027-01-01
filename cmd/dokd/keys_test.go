package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/pgtest"
	"github.com/Disdemon/DokForge/internal/seal"
	"github.com/Disdemon/DokForge/internal/state"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestUnlockSecrets(t *testing.T) {
	ctx := context.Background()
	url := pgtest.URL(t)
	open := func() *state.PostgresStore {
		t.Helper()
		s, err := state.Open(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		if err := migrateUp(ctx, s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	log := slog.New(slog.DiscardHandler)
	path := filepath.Join(t.TempDir(), "etc", "master.key")

	// The first start makes the key.
	if err := unlockSecrets(ctx, open(), path, log); err != nil {
		t.Fatal(err)
	}
	first, err := seal.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || (info.Mode().Perm() != 0o600 && os.PathSeparator == '/') {
		t.Fatalf("key file %v, %v", info, err)
	}
	if _, err := open().CreateProject(ctx, "shop", time.Now()); err == nil {
		t.Fatal("a store not unlocked made a project")
	}

	// Later starts use it.
	if err := unlockSecrets(ctx, open(), path, log); err != nil {
		t.Fatal(err)
	}
	if again, _ := seal.ReadFile(path); !seal.Equal(again, first) {
		t.Fatal("the key changed")
	}

	// Without it, dokd stops rather than make another.
	other := filepath.Join(t.TempDir(), "master.key")
	if err := unlockSecrets(ctx, open(), other, log); err == nil || !strings.Contains(err.Error(), "restore the key file") {
		t.Fatalf("missing key: %v", err)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatal("made a key when the database needs another")
	}
	wrong, _ := seal.NewKey()
	if err := seal.WriteFile(other, wrong); err != nil {
		t.Fatal(err)
	}
	if err := unlockSecrets(ctx, open(), other, log); err == nil {
		t.Fatal("unlocked with the wrong key")
	}

	// A rotation stopped after the data keys moved to the new key: the
	// new file replaces the old.
	next, _ := seal.NewKey()
	if err := seal.WriteFile(path+".new", next); err != nil {
		t.Fatal(err)
	}
	if _, err := open().RotateMasterKey(ctx, first, next); err != nil {
		t.Fatal(err)
	}
	if err := unlockSecrets(ctx, open(), path, log); err != nil {
		t.Fatal(err)
	}
	if k, _ := seal.ReadFile(path); !seal.Equal(k, next) {
		t.Fatal("the rotation was not finished")
	}
	if _, err := os.Stat(path + ".new"); !os.IsNotExist(err) {
		t.Fatal("the new key file is still there")
	}

	// One stopped before: the new file is dropped.
	if err := seal.WriteFile(path+".new", first); err != nil {
		t.Fatal(err)
	}
	if err := unlockSecrets(ctx, open(), path, log); err != nil {
		t.Fatal(err)
	}
	if k, _ := seal.ReadFile(path); !seal.Equal(k, next) {
		t.Fatal("an unfinished rotation replaced the key")
	}
	if _, err := os.Stat(path + ".new"); !os.IsNotExist(err) {
		t.Fatal("the unused new key file is still there")
	}
}
