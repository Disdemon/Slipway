// Package pgtest gives tests a fresh Postgres database each. It starts one
// private Postgres server per test binary (downloaded and cached on first
// use), or uses the server in DOKFORGE_TEST_DATABASE_URL if that is set.
//
// A package whose tests use it calls pgtest.Main from TestMain so the server
// is stopped when the tests end.
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"
	"github.com/jackc/pgx/v5"
)

var (
	once    sync.Once
	server  *embeddedpostgres.EmbeddedPostgres
	baseURL string
	tmpDir  string
	err     error
)

// Main runs the tests and stops the Postgres server afterwards.
func Main(m *testing.M) {
	code := m.Run()
	if server != nil {
		_ = server.Stop()
	}
	if tmpDir != "" {
		_ = os.RemoveAll(tmpDir)
	}
	os.Exit(code)
}

func start() {
	if u := os.Getenv("DOKFORGE_TEST_DATABASE_URL"); u != "" {
		baseURL = u
		return
	}
	port, perr := freePort()
	if perr != nil {
		err = perr
		return
	}
	tmpDir, err = os.MkdirTemp("", "dokforge-pgtest-")
	if err != nil {
		return
	}
	cache, _ := os.UserCacheDir()
	cfg := embeddedpostgres.DefaultConfig().
		Version(embeddedpostgres.V17).
		Port(uint32(port)).
		Username("dokforge").
		Password("dokforge").
		Database("postgres").
		RuntimePath(filepath.Join(tmpDir, "runtime")).
		DataPath(filepath.Join(tmpDir, "data")).
		CachePath(filepath.Join(cache, "dokforge", "embedded-postgres")).
		// For the tests of counted statements; it costs others nothing.
		StartParameters(map[string]string{"shared_preload_libraries": "pg_stat_statements"}).
		StartTimeout(60 * time.Second).
		Logger(io.Discard)
	// Test binaries run in parallel. On a cold cache they all download
	// Postgres at once, and on Windows all but one fail to move the
	// download into place; by the retry the cached copy is there.
	for attempt := 1; ; attempt++ {
		server = embeddedpostgres.NewDatabase(cfg)
		if err = server.Start(); err == nil {
			break
		}
		server = nil
		if attempt == 5 {
			return
		}
		_ = os.RemoveAll(filepath.Join(tmpDir, "runtime"))
		_ = os.RemoveAll(filepath.Join(tmpDir, "data"))
		time.Sleep(time.Duration(attempt) * 2 * time.Second)
	}
	baseURL = fmt.Sprintf("postgres://dokforge:dokforge@127.0.0.1:%d/postgres?sslmode=disable", port)
}

// URL creates an empty database for the calling test and returns its URL.
func URL(t testing.TB) string {
	t.Helper()
	once.Do(start)
	if err != nil {
		t.Fatalf("start test Postgres: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, cerr := pgx.Connect(ctx, baseURL)
	if cerr != nil {
		t.Fatalf("connect to test Postgres: %v", cerr)
	}
	defer admin.Close(ctx)

	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "t_" + hex.EncodeToString(b)
	// UTF-8 as in production, whatever the server was made with: a database
	// of plain bytes takes text that production refuses.
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" ENCODING 'UTF8' TEMPLATE template0"); err != nil {
		t.Fatalf("create test database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if c, err := pgx.Connect(ctx, baseURL); err == nil {
			_, _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(ctx)
		}
	})

	u, perr := url.Parse(baseURL)
	if perr != nil {
		t.Fatal(perr)
	}
	u.Path = "/" + name
	return u.String()
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
