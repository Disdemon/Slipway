// Command slipd is the Slipway control plane: API, desired state, job queue
// and the endpoint node agents dial out to.
package main

import (
	"cmp"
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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Disdemon/Slipway/internal/api"
	"github.com/Disdemon/Slipway/internal/auth"
	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/mcpserver"
	"github.com/Disdemon/Slipway/internal/mesh"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/upgrade"
	"github.com/Disdemon/Slipway/internal/version"
	"github.com/Disdemon/Slipway/internal/webui"
)

type config struct {
	apiAddr   string
	agentAddr string
	dataDir   string
	advertise []string
	acmeEmail string
	acmeDir   string
	hooksAddr string
	publicURL string
	tlsCert   string
	tlsKey    string
	socket    string
	meshCIDR  string
	meshPort  int
	masterKey string
	db        dbConfig
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if len(os.Args) > 1 && os.Args[1] == "admin" {
		if err := runAdmin(os.Args[2:], logger); err != nil {
			fmt.Fprintln(os.Stderr, "slipd admin:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "keys" {
		if err := runKeys(os.Args[2:], logger); err != nil {
			fmt.Fprintln(os.Stderr, "slipd keys:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "upgrade" {
		if err := runUpgrade(os.Args[2:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return
			}
			fmt.Fprintln(os.Stderr, "slipd upgrade:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "verify-release" {
		if err := runVerifyRelease(os.Args[2:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return
			}
			fmt.Fprintln(os.Stderr, "slipd verify-release:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "restore" {
		if err := runRestore(os.Args[2:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return
			}
			fmt.Fprintln(os.Stderr, "slipd restore:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := runMigrate(os.Args[2:], logger); err != nil {
			fmt.Fprintln(os.Stderr, "slipd migrate:", err)
			os.Exit(1)
		}
		return
	}

	var cfg config
	var advertise string
	flag.StringVar(&cfg.apiAddr, "addr", envOr("SLIPD_ADDR", "127.0.0.1:7070"), "address of the dashboard and HTTP API; beyond loopback, give it HTTPS with --tls-cert or a proxy (env SLIPD_ADDR)")
	flag.StringVar(&cfg.tlsCert, "tls-cert", os.Getenv("SLIPD_TLS_CERT"), "certificate file (PEM) to serve the dashboard and API over HTTPS, with --tls-key (env SLIPD_TLS_CERT)")
	flag.StringVar(&cfg.tlsKey, "tls-key", os.Getenv("SLIPD_TLS_KEY"), "private key file (PEM) for --tls-cert (env SLIPD_TLS_KEY)")
	flag.StringVar(&cfg.socket, "socket", os.Getenv("SLIPD_SOCKET"), "also serve the dashboard and API on this Unix socket, for the node's edge proxy to reach (env SLIPD_SOCKET); see docs/adr/0015-install.md")
	flag.StringVar(&cfg.meshCIDR, "mesh-cidr", envOr("SLIPD_MESH_CIDR", mesh.DefaultCIDR), "address range of the WireGuard mesh between servers; it must not overlap their own networks, and cannot change once servers have joined (env SLIPD_MESH_CIDR); see docs/adr/0016-mesh.md")
	flag.IntVar(&cfg.meshPort, "mesh-port", envInt("SLIPD_MESH_PORT", mesh.DefaultPort), "UDP port WireGuard listens on, on every server; another one when something else there has it (env SLIPD_MESH_PORT)")
	flag.StringVar(&cfg.agentAddr, "agent-addr", envOr("SLIPD_AGENT_ADDR", ":7443"), "address agents connect to (env SLIPD_AGENT_ADDR)")
	flag.StringVar(&cfg.dataDir, "data-dir", envOr("SLIPD_DATA_DIR", defaultDataDir()), "directory for state, the cluster CA and signing keys (env SLIPD_DATA_DIR)")
	flag.StringVar(&advertise, "advertise", os.Getenv("SLIPD_ADVERTISE"), "comma-separated host names or IPs agents use to reach slipd; the first goes into join commands (env SLIPD_ADVERTISE)")
	flag.StringVar(&cfg.acmeEmail, "acme-email", os.Getenv("SLIPD_ACME_EMAIL"), "contact address for the certificate authorities that issue HTTPS certificates; recommended (env SLIPD_ACME_EMAIL)")
	flag.StringVar(&cfg.acmeDir, "acme-directory", os.Getenv("SLIPD_ACME_DIRECTORY"), "the ACME directory wildcard certificates come from; empty is Let's Encrypt (env SLIPD_ACME_DIRECTORY)")
	flag.StringVar(&cfg.hooksAddr, "hooks-addr", os.Getenv("SLIPD_HOOKS_ADDR"), "address of a listener that serves only GitHub webhooks, which may face the internet; off when empty (env SLIPD_HOOKS_ADDR)")
	flag.StringVar(&cfg.publicURL, "public-url", os.Getenv("SLIPD_PUBLIC_URL"), "base URL GitHub reaches the webhook listener at, such as https://slip.example.com; shown in webhook settings (env SLIPD_PUBLIC_URL)")
	cfg.db.register(flag.CommandLine)
	masterKeyFlag(flag.CommandLine, &cfg.masterKey)
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "usage: slipd [flags]\n       slipd migrate [flags] status | up | down [n]\n       slipd admin [flags] create | password --email EMAIL\n       slipd keys [flags] rotate\n       slipd upgrade [--version vX.Y.Z] | status | undo\n       slipd restore [--backup NAME | --file PATH] [--list]\n       slipd verify-release [--version vX.Y.Z] DIR")
		flag.PrintDefaults()
	}
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("slipd " + version.Get().String())
		return
	}

	if (cfg.tlsCert == "") != (cfg.tlsKey == "") {
		fmt.Fprintln(os.Stderr, "slipd: give --tls-cert and --tls-key together")
		os.Exit(2)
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
	// An upgrade waits for changes of the database that take long.
	at, migrated := upgrade.NoteMigrations(cfg.dataDir)
	migrator.OnUp = func(m state.Migration) { at(fmt.Sprintf("%04d_%s", m.Version, m.Name)) }
	ran, err := migrator.Up(ctx)
	migrated()
	if err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	for _, m := range ran {
		logger.Info("database migrated", "migration", fmt.Sprintf("%04d_%s", m.Version, m.Name))
	}
	// Held while slipd runs, so slipd keys rotate knows to wait.
	lock, ok, err := store.HoldServingLock(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("another slipd is running on this database")
	}
	defer lock.Release()
	if err := unlockSecrets(ctx, store, masterKeyPath(cfg.masterKey, cfg.dataDir), logger); err != nil {
		return err
	}
	_, agentPort, err := net.SplitHostPort(cfg.agentAddr)
	if err != nil {
		return fmt.Errorf("agent-addr: %w", err)
	}
	githubWeb := cmp.Or(os.Getenv("SLIPD_GITHUB_WEB_URL"), webui.GitHub)
	cp, err := controlplane.New(controlplane.Config{
		DataDir:       cfg.dataDir,
		Hosts:         cfg.advertise,
		AgentEndpoint: net.JoinHostPort(cfg.advertise[0], agentPort),
		ACMEEmail:     cfg.acmeEmail,
		ACMEDirectory: cfg.acmeDir,
		PublicURL:     cfg.publicURL,
		MeshCIDR:      cfg.meshCIDR,
		MeshPort:      cfg.meshPort,
		// For testing against a stand-in GitHub only; not flags, so they
		// are not mistaken for GitHub Enterprise support.
		GitHubAPI: os.Getenv("SLIPD_GITHUB_API_URL"),
		GitHubWeb: githubWeb,
		// Likewise for stand-in cloud and DNS APIs.
		CloudAPIs: map[string]string{
			"hetzner":      os.Getenv("SLIPD_HETZNER_API_URL"),
			"digitalocean": os.Getenv("SLIPD_DIGITALOCEAN_API_URL"),
		},
		CloudflareAPI: os.Getenv("SLIPD_CLOUDFLARE_API_URL"),
		Upgrades:      upgradeConfig(cfg, true),
		VerifyTested:  testedVerifier(filepath.Join(cfg.dataDir, "sigstore")),
		Backups:       backupConfig(cfg),
		Logger:        logger,
	}, store)
	if err != nil {
		return err
	}

	agentLis, err := net.Listen("tcp", cfg.agentAddr)
	if err != nil {
		return err
	}
	authn, err := auth.New(ctx, store, logger)
	if err != nil {
		return err
	}
	if err := writeSetupCode(cfg.dataDir, authn); err != nil {
		return err
	}
	grpcSrv := cp.NewGRPCServer()
	apiHandler := api.NewHandler(cp, api.Options{Auth: authn, UI: webui.Handler(githubWeb), Log: logger, PublicURL: cfg.publicURL})
	// AI agents reach the same API over MCP at /mcp (ADR-040).
	mux := http.NewServeMux()
	mux.Handle(mcpserver.Path, mcpserver.HTTPHandler(apiHandler, logger, mcpserver.Options{Version: version.Version}))
	mux.Handle("/", apiHandler)
	// A status page's domain reaches only its page (ADR-041).
	handler := api.StatusHosts(cp, logger, mux)
	httpSrv := &http.Server{
		Addr:              cfg.apiAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	var sockSrv *http.Server
	var sockLis net.Listener
	if cfg.socket != "" {
		if sockLis, err = listenSocket(cfg.socket); err != nil {
			return err
		}
		sockSrv = &http.Server{Handler: api.BehindProxy(handler), ReadHeaderTimeout: 10 * time.Second}
	}
	if cfg.tlsCert == "" && !loopback(cfg.apiAddr) {
		logger.Warn("the dashboard and API listen beyond loopback without HTTPS; passwords and tokens cross the network in the clear. "+
			"Give slipd --tls-cert and --tls-key, or put a proxy that serves HTTPS in front of it", "addr", cfg.apiAddr)
	}

	errc := make(chan error, 5)
	if sockSrv != nil {
		go func() { errc <- sockSrv.Serve(sockLis) }()
	}
	// Both end with ctx, before the lock and the database go.
	background, stopBackground := context.WithCancel(ctx)
	defer stopBackground()
	var running sync.WaitGroup
	running.Go(func() { cp.Run(background) })
	running.Go(func() {
		if err := lock.Watch(background, 5*time.Second, logger); err != nil {
			errc <- err
		}
	})
	go func() { errc <- grpcSrv.Serve(agentLis) }()
	go func() {
		if cfg.tlsCert != "" {
			errc <- httpSrv.ListenAndServeTLS(cfg.tlsCert, cfg.tlsKey)
			return
		}
		errc <- httpSrv.ListenAndServe()
	}()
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
		"socket", cfg.socket,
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
	if sockSrv != nil {
		if err := sockSrv.Shutdown(shutdownCtx); err != nil && runErr == nil {
			runErr = err
		}
	}
	stopBackground()
	ended := make(chan struct{})
	go func() { running.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-shutdownCtx.Done():
	}
	if errors.Is(runErr, http.ErrServerClosed) {
		runErr = nil
	}
	return runErr
}

// listenSocket listens on a Unix socket only its owner can use, replacing a
// socket a previous run left behind.
func listenSocket(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("socket: %s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	lis, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("socket: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		lis.Close()
		return nil, err
	}
	return lis, nil
}

// setupCodeFile holds the first-account setup code while there is no
// account, so the installer can show it (docs/adr/0015-install.md).
const setupCodeFile = "setup-code"

func writeSetupCode(dataDir string, authn *auth.Service) error {
	path := filepath.Join(dataDir, setupCodeFile)
	code := authn.SetupCode()
	if code == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	authn.OnSetupDone = func() { _ = os.Remove(path) }
	return os.WriteFile(path, []byte(code+"\n"), 0o600)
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

// envInt is a number of the environment; what is none stays out of range, so
// that it is refused like one given as a flag.
func envInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return -1
	}
	return n
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

// loopback reports whether a listen address is reachable only from this host.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
