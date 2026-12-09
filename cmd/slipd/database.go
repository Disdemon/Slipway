package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/fileutil"
	"github.com/Disdemon/Slipway/internal/state"
)

// dbConfig says which database slipd uses.
type dbConfig struct {
	url         string
	devPostgres bool
	dataDir     string
}

func (c *dbConfig) register(fs *flag.FlagSet) {
	fs.StringVar(&c.url, "database-url", os.Getenv("SLIPD_DATABASE_URL"), "Postgres connection URL, such as postgres://slipway:secret@localhost/slipway (env SLIPD_DATABASE_URL)")
	fs.BoolVar(&c.devPostgres, "dev-postgres", envBool("SLIPD_DEV_POSTGRES"), "run a private Postgres in the data directory instead of --database-url; for trying Slipway out and development (env SLIPD_DEV_POSTGRES)")
}

// openDatabase connects to the configured database, starting the private
// one first if asked to. The returned function stops everything it started.
func openDatabase(ctx context.Context, c dbConfig, logger *slog.Logger) (*state.PostgresStore, func(), error) {
	if c.devPostgres && c.url != "" {
		return nil, nil, errors.New("use --database-url or --dev-postgres, not both")
	}
	url := c.url
	stop := func() {}
	if c.devPostgres {
		var err error
		url, stop, err = startDevPostgres(filepath.Join(c.dataDir, "postgres"), logger)
		if err != nil {
			return nil, nil, err
		}
	}
	if url == "" {
		return nil, nil, errors.New("slipd needs a Postgres database: set --database-url (or SLIPD_DATABASE_URL), or pass --dev-postgres to run a private one")
	}
	store, err := state.Open(ctx, url)
	if err != nil {
		stop()
		return nil, nil, err
	}
	return store, func() { store.Close(); stop() }, nil
}

// startDevPostgres runs Postgres from dir, creating it on first use with a
// random password and port. Postgres listens on localhost only. If it is
// already running (slipd migrate while slipd runs, or after slipd was killed)
// it is used as it is and left running.
func startDevPostgres(dir string, logger *slog.Logger) (string, func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	password, err := devPassword(filepath.Join(dir, "password"), filepath.Join(dir, "data"))
	if err != nil {
		return "", nil, err
	}
	port, err := devPort(filepath.Join(dir, "port"))
	if err != nil {
		return "", nil, err
	}
	url := fmt.Sprintf("postgres://slipway:%s@127.0.0.1:%d/slipway?sslmode=disable", password, port)
	if devPostgresRunning(url) {
		logger.Info("using the private Postgres that is already running", "dir", dir, "port", port)
		return url, func() {}, nil
	}
	// Starting clears the runtime directory, which would pull the binaries
	// out from under a server that is running but not answering.
	if pid, ok := postmasterPID(filepath.Join(dir, "data")); ok && processAlive(pid) {
		return "", nil, fmt.Errorf("a Postgres server (pid %d) is already using %s but does not answer on port %d; stop it, then start slipd again",
			pid, filepath.Join(dir, "data"), port)
	}
	logFile, err := os.OpenFile(filepath.Join(dir, "postgres.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", nil, err
	}
	cache, _ := os.UserCacheDir()
	pg := embeddedpostgres.NewDatabase(embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V17).
		Port(uint32(port)).
		Username("slipway").
		Password(password).
		Database("slipway").
		DataPath(filepath.Join(dir, "data")).
		RuntimePath(filepath.Join(dir, "runtime")).
		CachePath(filepath.Join(cache, "slipway", "embedded-postgres")).
		StartTimeout(2 * time.Minute).
		Logger(io.Writer(logFile)))
	logger.Info("starting private Postgres (the first time, this downloads it)", "dir", dir)
	if err := pg.Start(); err != nil {
		_ = logFile.Close()
		return "", nil, fmt.Errorf("start private Postgres (see %s): %w", filepath.Join(dir, "postgres.log"), err)
	}
	stop := func() {
		if err := pg.Stop(); err != nil {
			logger.Warn("stop private Postgres", "err", err)
		}
		_ = logFile.Close()
	}
	return url, stop, nil
}

// postmasterPID reads the process ID from a Postgres data directory's
// postmaster.pid, which exists while a server runs (or after a crash).
func postmasterPID(dataDir string) (int, bool) {
	b, err := os.ReadFile(filepath.Join(dataDir, "postmaster.pid"))
	if err != nil {
		return 0, false
	}
	first, _, _ := strings.Cut(string(b), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(first))
	return pid, err == nil && pid > 0
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false // on Windows, FindProcess fails for a process that is gone
	}
	defer p.Release()
	if runtime.GOOS == "windows" {
		return true
	}
	return p.Signal(syscall.Signal(0)) == nil
}

func devPostgresRunning(url string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return false
	}
	_ = conn.Close(ctx)
	return true
}

// devPort returns the private Postgres port, choosing a free one on first
// use. It stays the same so a running server can be found again.
func devPort(file string) (int, error) {
	if b, err := os.ReadFile(file); err == nil {
		return strconv.Atoi(strings.TrimSpace(string(b)))
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	port, err := freePort()
	if err != nil {
		return 0, err
	}
	return port, fileutil.WriteAtomic(file, []byte(strconv.Itoa(port)+"\n"), 0o600)
}

// devPassword returns the private Postgres password, creating one if the
// database has not been created yet.
func devPassword(file, dataDir string) (string, error) {
	b, err := os.ReadFile(file)
	if err == nil {
		return strings.TrimSpace(string(b)), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if _, err := os.Stat(dataDir); err == nil {
		return "", fmt.Errorf("private Postgres data exists in %s but its password file %s is missing", dataDir, file)
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	password := hex.EncodeToString(raw)
	if err := fileutil.WriteAtomic(file, []byte(password+"\n"), 0o600); err != nil {
		return "", err
	}
	return password, nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// runMigrate implements "slipd migrate status|up|down [n]".
func runMigrate(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("slipd migrate", flag.ExitOnError)
	var db dbConfig
	db.register(fs)
	fs.StringVar(&db.dataDir, "data-dir", envOr("SLIPD_DATA_DIR", defaultDataDir()), "data directory, for --dev-postgres (env SLIPD_DATA_DIR)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: slipd migrate [flags] status | up | down [n]")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		fs.Usage()
		os.Exit(2)
	}

	ctx := context.Background()
	store, closeDB, err := openDatabase(ctx, db, logger)
	if err != nil {
		return err
	}
	defer closeDB()
	m, err := state.NewMigrator(store.Pool())
	if err != nil {
		return err
	}

	switch cmd := fs.Arg(0); cmd {
	case "status":
		status, err := m.Status(ctx)
		for _, st := range status {
			mark := "pending"
			if st.Applied {
				mark = "applied"
			}
			fmt.Printf("%04d_%s\t%s\n", st.Version, st.Name, mark)
		}
		return err
	case "up":
		ran, err := m.Up(ctx)
		for _, mig := range ran {
			fmt.Printf("applied %04d_%s\n", mig.Version, mig.Name)
		}
		if err == nil && len(ran) == 0 {
			fmt.Println("already up to date")
		}
		return err
	case "down":
		n := 1
		if fs.NArg() > 1 {
			if n, err = strconv.Atoi(fs.Arg(1)); err != nil || n < 1 {
				return fmt.Errorf("down: %q is not a positive number", fs.Arg(1))
			}
		}
		ran, err := m.Down(ctx, n)
		for _, mig := range ran {
			fmt.Printf("rolled back %04d_%s\n", mig.Version, mig.Name)
		}
		return err
	default:
		return fmt.Errorf("unknown migrate command %q; want status, up or down", cmd)
	}
}

func envBool(key string) bool {
	v, _ := strconv.ParseBool(os.Getenv(key))
	return v
}
