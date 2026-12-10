// Command slipd is the Slipway control plane: API, desired state, job queue
// and the endpoint node agents dial out to.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Disdemon/Slipway/internal/api"
	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/version"
)

type config struct {
	apiAddr   string
	agentAddr string
	dataDir   string
	advertise []string
	acmeEmail string
	hooksAddr string
	publicURL string
	db        dbConfig
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := runMigrate(os.Args[2:], logger); err != nil {
			fmt.Fprintln(os.Stderr, "slipd migrate:", err)
			os.Exit(1)
		}
		return
	}

	var cfg config
	var advertise string
	flag.StringVar(&cfg.apiAddr, "addr", envOr("SLIPD_ADDR", "127.0.0.1:7070"), "address of the HTTP API; it has no authentication yet, so keep it on loopback (env SLIPD_ADDR)")
	flag.StringVar(&cfg.agentAddr, "agent-addr", envOr("SLIPD_AGENT_ADDR", ":7443"), "address agents connect to (env SLIPD_AGENT_ADDR)")
	flag.StringVar(&cfg.dataDir, "data-dir", envOr("SLIPD_DATA_DIR", defaultDataDir()), "directory for state, the cluster CA and signing keys (env SLIPD_DATA_DIR)")
	flag.StringVar(&advertise, "advertise", os.Getenv("SLIPD_ADVERTISE"), "comma-separated host names or IPs agents use to reach slipd; the first goes into join commands (env SLIPD_ADVERTISE)")
	flag.StringVar(&cfg.acmeEmail, "acme-email", os.Getenv("SLIPD_ACME_EMAIL"), "contact address for the certificate authorities that issue HTTPS certificates; recommended (env SLIPD_ACME_EMAIL)")
	flag.StringVar(&cfg.hooksAddr, "hooks-addr", os.Getenv("SLIPD_HOOKS_ADDR"), "address of a listener that serves only GitHub webhooks, which may face the internet; off when empty (env SLIPD_HOOKS_ADDR)")
	flag.StringVar(&cfg.publicURL, "public-url", os.Getenv("SLIPD_PUBLIC_URL"), "base URL GitHub reaches the webhook listener at, such as https://slip.example.com; shown in webhook settings (env SLIPD_PUBLIC_URL)")
	cfg.db.register(flag.CommandLine)
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "usage: slipd [flags]\n       slipd migrate [flags] status | up | down [n]")
		flag.PrintDefaults()
	}
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("slipd " + version.Get().String())
		return
	}

	if cfg.publicURL != "" {
		if u, err := url.Parse(cfg.publicURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			fmt.Fprintln(os.Stderr, "slipd: --public-url must be a URL such as https://slip.example.com")
			os.Exit(2)
		}
	}
	cfg.db.dataDir = cfg.dataDir
	cfg.advertise = splitList(advertise)
	if len(cfg.advertise) == 0 {
		cfg.advertise = defaultAdvertise()
	}

	if err := run(cfg, logger); err != nil {
		logger.Error("slipd stopped", "err", err)
		os.Exit(1)
	}
}

func run(cfg config, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := os.MkdirAll(cfg.dataDir, 0o700); err != nil {
		return err
	}
	store, closeDB, err := openDatabase(ctx, cfg.db, logger)
	if err != nil {
		return err
	}
	defer closeDB()
	migrator, err := state.NewMigrator(store.Pool())
	if err != nil {
		return err
	}
	ran, err := migrator.Up(ctx)
	if err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	for _, m := range ran {
		logger.Info("database migrated", "migration", fmt.Sprintf("%04d_%s", m.Version, m.Name))
	}
	_, agentPort, err := net.SplitHostPort(cfg.agentAddr)
	if err != nil {
		return fmt.Errorf("agent-addr: %w", err)
	}
	cp, err := controlplane.New(controlplane.Config{
		DataDir:       cfg.dataDir,
		Hosts:         cfg.advertise,
		AgentEndpoint: net.JoinHostPort(cfg.advertise[0], agentPort),
		ACMEEmail:     cfg.acmeEmail,
		PublicURL:     cfg.publicURL,
		Logger:        logger,
	}, store)
	if err != nil {
		return err
	}

	agentLis, err := net.Listen("tcp", cfg.agentAddr)
	if err != nil {
		return err
	}
	grpcSrv := cp.NewGRPCServer()
	httpSrv := &http.Server{
		Addr:              cfg.apiAddr,
		Handler:           api.NewHandler(cp, logger),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errc := make(chan error, 3)
	go func() { errc <- grpcSrv.Serve(agentLis) }()
	go func() { errc <- httpSrv.ListenAndServe() }()
	var hooksSrv *http.Server
	if cfg.hooksAddr != "" {
		hooksSrv = &http.Server{
			Addr:              cfg.hooksAddr,
			Handler:           api.NewHooksHandler(cp, logger),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       time.Minute,
		}
		go func() { errc <- hooksSrv.ListenAndServe() }()
		logger.Info("webhook listener started", "addr", cfg.hooksAddr, "public_url", cfg.publicURL)
		if cfg.publicURL == "" {
			logger.Warn("no --public-url: webhook settings will show only the path")
		}
	}
	logger.Info("slipd started",
		"version", version.Version,
		"api", cfg.apiAddr,
		"agents", cfg.agentAddr,
		"advertise", strings.Join(cfg.advertise, ","),
		"data_dir", cfg.dataDir,
		"ca_fingerprint", cp.CAFingerprint())

	var runErr error
	select {
	case runErr = <-errc:
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Watch streams never finish on their own, so stop them rather than wait.
	grpcSrv.Stop()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil && runErr == nil {
		runErr = err
	}
	if hooksSrv != nil {
		if err := hooksSrv.Shutdown(shutdownCtx); err != nil && runErr == nil {
			runErr = err
		}
	}
	if errors.Is(runErr, http.ErrServerClosed) {
		runErr = nil
	}
	return runErr
}

func defaultDataDir() string {
	if runtime.GOOS == "linux" {
		return "/var/lib/slipd"
	}
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "slipway", "slipd")
	}
	return "slipd-data"
}

func defaultAdvertise() []string {
	hosts := []string{}
	if h, err := os.Hostname(); err == nil && h != "" {
		hosts = append(hosts, h)
	}
	return append(hosts, "localhost", "127.0.0.1")
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}
