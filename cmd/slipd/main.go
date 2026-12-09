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
}

func main() {
	var cfg config
	var advertise string
	flag.StringVar(&cfg.apiAddr, "addr", envOr("SLIPD_ADDR", "127.0.0.1:7070"), "address of the HTTP API; it has no authentication yet, so keep it on loopback (env SLIPD_ADDR)")
	flag.StringVar(&cfg.agentAddr, "agent-addr", envOr("SLIPD_AGENT_ADDR", ":7443"), "address agents connect to (env SLIPD_AGENT_ADDR)")
	flag.StringVar(&cfg.dataDir, "data-dir", envOr("SLIPD_DATA_DIR", defaultDataDir()), "directory for state, the cluster CA and signing keys (env SLIPD_DATA_DIR)")
	flag.StringVar(&advertise, "advertise", os.Getenv("SLIPD_ADVERTISE"), "comma-separated host names or IPs agents use to reach slipd; the first goes into join commands (env SLIPD_ADVERTISE)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("slipd " + version.Get().String())
		return
	}

	cfg.advertise = splitList(advertise)
	if len(cfg.advertise) == 0 {
		cfg.advertise = defaultAdvertise()
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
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
	store, err := state.OpenFileStore(filepath.Join(cfg.dataDir, "state.json"))
	if err != nil {
		return err
	}
	_, agentPort, err := net.SplitHostPort(cfg.agentAddr)
	if err != nil {
		return fmt.Errorf("agent-addr: %w", err)
	}
	cp, err := controlplane.New(controlplane.Config{
		DataDir:       cfg.dataDir,
		Hosts:         cfg.advertise,
		AgentEndpoint: net.JoinHostPort(cfg.advertise[0], agentPort),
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

	errc := make(chan error, 2)
	go func() { errc <- grpcSrv.Serve(agentLis) }()
	go func() { errc <- httpSrv.ListenAndServe() }()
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
