package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/Disdemon/Slipway/internal/seal"
	"github.com/Disdemon/Slipway/internal/state"
)

// masterKeyFlag registers --master-key-file. An empty value means the
// file master.key in the data directory.
func masterKeyFlag(fs *flag.FlagSet, path *string) {
	fs.StringVar(path, "master-key-file", os.Getenv("SLIPD_MASTER_KEY_FILE"),
		"file holding the master key that the secrets slipd stores are sealed with; made on first start. "+
			"Back it up: without it they cannot be read (env SLIPD_MASTER_KEY_FILE; default master.key in the data directory); see docs/adr/0027-secrets-at-rest.md")
}

func masterKeyPath(path, dataDir string) string {
	if path != "" {
		return path
	}
	return filepath.Join(dataDir, "master.key")
}

// unlockSecrets reads the master key, making it if this database has no
// secrets sealed yet, and gives it to the store. It finishes a rotation
// that stopped between re-wrapping the data keys and renaming the new key
// file into place.
func unlockSecrets(ctx context.Context, store *state.PostgresStore, path string, logger *slog.Logger) error {
	want, err := store.MasterKeyID(ctx)
	if err != nil {
		return err
	}
	next := path + ".new"
	if k, err := seal.ReadFile(next); err == nil {
		if want != "" && k.ID() == want {
			if err := os.Rename(next, path); err != nil {
				return err
			}
			logger.Info("finished rotating the master key", "file", path)
		} else if err := os.Remove(next); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	master, err := seal.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && want == "":
		if master, err = seal.NewKey(); err != nil {
			return err
		}
		if err := seal.WriteFile(path, master); err != nil {
			return fmt.Errorf("write the master key: %w", err)
		}
		logger.Warn("made the master key that seals the secrets slipd stores; back it up, with your database backups: "+
			"without it they cannot be read", "file", path)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("no master key at %s, and the database's secrets are sealed with one (id %s): "+
			"restore the key file from your backup, or point --master-key-file at it", path, want)
	case err != nil:
		return err
	}
	n, err := store.UnlockSecrets(ctx, master, time.Now())
	if err != nil {
		return fmt.Errorf("unlock secrets with %s: %w", path, err)
	}
	if n > 0 {
		logger.Info("sealed secrets stored as plain text", "count", n)
	}
	return nil
}

const keysUsage = `usage: slipd keys [flags] rotate

rotate  makes a new master key and wraps every data key with it, then
        replaces the key file. Stop slipd first; the secrets themselves
        are not rewritten. Database backups made before keep needing the
        old key.
`

// runKeys manages the master key (ADR-027).
func runKeys(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("slipd keys", flag.ExitOnError)
	var db dbConfig
	var keyFile string
	db.register(fs)
	fs.StringVar(&db.dataDir, "data-dir", envOr("SLIPD_DATA_DIR", defaultDataDir()), "data directory (env SLIPD_DATA_DIR)")
	masterKeyFlag(fs, &keyFile)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), keysUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() != 1 || fs.Arg(0) != "rotate" {
		fs.Usage()
		os.Exit(2)
	}
	path := masterKeyPath(keyFile, db.dataDir)

	ctx := context.Background()
	store, closeDB, err := openDatabase(ctx, db, logger)
	if err != nil {
		return err
	}
	defer closeDB()
	lock, ok, err := store.HoldServingLock(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("slipd is running on this database; stop it first (systemctl stop slipd)")
	}
	defer lock.Release()
	if err := migrateUp(ctx, store); err != nil {
		return err
	}
	if err := unlockSecrets(ctx, store, path, logger); err != nil {
		return err
	}
	current, err := seal.ReadFile(path)
	if err != nil {
		return err
	}
	next, err := seal.NewKey()
	if err != nil {
		return err
	}
	// The new key is on disk before any data key needs it; unlockSecrets
	// finishes the rename if this stops part way.
	if err := seal.WriteFile(path+".new", next); err != nil {
		return err
	}
	n, err := store.RotateMasterKey(ctx, current, next)
	if err != nil {
		_ = os.Remove(path + ".new")
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	fmt.Printf("Rotated the master key in %s: %d data keys re-wrapped. Back up the new key file.\n", path, n)
	return nil
}

func migrateUp(ctx context.Context, store *state.PostgresStore) error {
	m, err := state.NewMigrator(store.Pool())
	if err != nil {
		return err
	}
	if _, err := m.Up(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	return nil
}
