package cpbackup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/fileutil"
	"github.com/Disdemon/Slipway/internal/seal"
)

// GenerationJump is how far a restore moves every server's desired-state
// generation ahead. A server refuses a generation older than the one it
// has, and it may have had changes after the backup was made: the jump puts
// the restored control plane's next one past those.
const GenerationJump = 1_000_000

// Restore puts an extracted backup in place on a fresh server: the
// database into the empty one in src, then the master key and the data
// directory's files. slipd must not be running.
func Restore(ctx context.Context, src Source, dir string, m Manifest) error {
	if _, err := seal.ParseFile(mustRead(filepath.Join(dir, masterName))); err != nil {
		return fmt.Errorf("the backup's master key: %w", err)
	}
	script := fmt.Sprintf(`pg_restore --exit-on-error --single-transaction --no-owner --dbname="$DATABASE_URL" /backup/%s &&
exec psql --quiet -v ON_ERROR_STOP=1 --dbname="$DATABASE_URL" -c 'UPDATE nodes SET generation = generation + %d'`, dumpName, GenerationJump)
	if err := src.postgres(ctx, dir, script); err != nil {
		return fmt.Errorf("restore slipd's database: %w", err)
	}
	master := mustRead(filepath.Join(dir, masterName))
	if old, err := os.ReadFile(src.MasterKeyFile); err == nil && !bytes.Equal(old, master) {
		// A key slipd made before the restore; keep it rather than lose it.
		aside := src.MasterKeyFile + ".replaced-" + time.Now().UTC().Format(stamp)
		if err := os.Rename(src.MasterKeyFile, aside); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(src.MasterKeyFile), 0o700); err != nil {
		return err
	}
	if err := fileutil.WriteAtomic(src.MasterKeyFile, master, 0o600); err != nil {
		return fmt.Errorf("write the master key: %w", err)
	}
	for _, rel := range m.Files {
		from := filepath.Join(dir, "data", filepath.FromSlash(rel))
		to := filepath.Join(src.DataDir, filepath.FromSlash(rel))
		if !strings.HasPrefix(to, filepath.Clean(src.DataDir)+string(filepath.Separator)) {
			return fmt.Errorf("the backup's file %q is outside the data directory", rel)
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		info, err := os.Stat(from)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := fileutil.WriteAtomic(to, data, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func mustRead(p string) []byte {
	b, _ := os.ReadFile(p)
	return b
}
