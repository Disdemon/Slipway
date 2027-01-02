package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/term"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/cpbackup"
	"github.com/Disdemon/DokForge/internal/s3"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/upgrade"
	"github.com/Disdemon/DokForge/internal/version"
)

// backupConfig is how dokd backs itself up. See
// docs/adr/0030-control-plane-backup.md.
func backupConfig(cfg config) controlplane.ControlPlaneBackupConfig {
	bc := controlplane.ControlPlaneBackupConfig{Source: cpbackup.Source{
		DataDir:       cfg.dataDir,
		MasterKeyFile: masterKeyPath(cfg.masterKey, cfg.dataDir),
		DatabaseURL:   cfg.db.url,
		PostgresImage: envOr("DOKD_BACKUP_POSTGRES_IMAGE", ownPostgres()),
	}}
	switch {
	case runtime.GOOS != "linux":
		bc.Blocked = "DokForge can back itself up when it was set up with its installer, install.sh, on a Linux server"
	case cfg.db.devPostgres || cfg.db.url == "":
		bc.Blocked = "dokd runs on its private development database; control-plane backups need a server set up with install.sh"
	default:
		if _, err := exec.LookPath("docker"); err != nil {
			bc.Blocked = "the server has no Docker, which runs pg_dump for control-plane backups"
		}
	}
	return bc
}

// backupBeforeUpgrade is `dokd upgrade`'s backup of the control plane,
// made here rather than by the running dokd.
func backupBeforeUpgrade(cfg config) func(context.Context) error {
	return func(ctx context.Context) error {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		store, closeDB, err := openDatabase(ctx, cfg.db, logger)
		if err != nil {
			return err
		}
		defer closeDB()
		if _, err := store.ControlPlaneBackup(ctx); errors.Is(err, state.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		if err := unlockSecrets(ctx, store, masterKeyPath(cfg.masterKey, cfg.dataDir), logger); err != nil {
			return err
		}
		advertise := splitList(os.Getenv("DOKD_ADVERTISE"))
		_, port, _ := net.SplitHostPort(envOr("DOKD_AGENT_ADDR", ":7443"))
		endpoint := ""
		if len(advertise) > 0 {
			endpoint = net.JoinHostPort(advertise[0], port)
		}
		cp, err := controlplane.New(controlplane.Config{DataDir: cfg.dataDir, Hosts: advertise, AgentEndpoint: endpoint,
			PublicURL: os.Getenv("DOKD_PUBLIC_URL"), Backups: backupConfig(cfg), Logger: logger}, store)
		if err != nil {
			return err
		}
		res, err := cp.BackUpControlPlane(ctx, controlplane.CPBackupUpgrade)
		if err != nil {
			return fmt.Errorf("back up the control plane before upgrading: %w (pass --skip-backup to upgrade without one)", err)
		}
		fmt.Printf("Backed up the control plane: %s (%s)\n", res.Name, size(res.Size))
		return nil
	}
}

const restoreUsage = `usage:
  dokd restore [--backup NAME | --file PATH] [--list]
      Restore the control plane from a backup onto this server: a fresh
      install whose dokd has not started yet (install.sh --restore runs
      this). It restores dokd's database, the master key, the cluster CA
      and the state signing key. Without --file it reads the backups in
      your S3 storage and restores the newest, or --backup NAME.
      It asks for the storage and the recovery key, or takes them from
      DOKD_RESTORE_ENDPOINT, _BUCKET, _REGION, _PREFIX, _PATH_STYLE,
      _ACCESS_KEY and _SECRET_KEY, and DOKD_RECOVERY_KEY.
`

// notesFile, in the data directory, is what to do after a restore, for
// install.sh to show once DokForge is running.
const notesFile = "restore-notes.txt"

// runRestore is `dokd restore`.
func runRestore(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	loadEnvFile(envFile)
	fs := flag.NewFlagSet("dokd restore", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), restoreUsage) }
	name := fs.String("backup", os.Getenv("DOKD_RESTORE_BACKUP"), "the backup to restore; the newest when empty")
	file := fs.String("file", "", "a backup file downloaded from the bucket, instead of the storage")
	list := fs.Bool("list", false, "list the backups in the storage, and restore nothing")
	dataDir := fs.String("data-dir", envOr("DOKD_DATA_DIR", defaultDataDir()), "dokd's data directory (env DOKD_DATA_DIR)")
	var cfg config
	masterKeyFlag(fs, &cfg.masterKey)
	cfg.db.register(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return fmt.Errorf("unknown argument %q", fs.Arg(0))
	}
	cfg.dataDir = *dataDir
	bc := backupConfig(cfg)
	if bc.Blocked != "" {
		return errors.New(strings.Replace(bc.Blocked, "backups need", "restores need", 1))
	}
	in := newAsker()
	defer in.close()

	var bucket *s3.Client
	var prefix string
	if *file == "" {
		b, p, err := in.storage()
		if err != nil {
			return err
		}
		bucket, prefix = b, p
		backups, err := cpbackup.List(ctx, bucket, prefix)
		if err != nil {
			return fmt.Errorf("list the backups in %s: %w", bucket.Bucket, err)
		}
		if *list {
			printBackups(os.Stdout, backups)
			return nil
		}
		if len(backups) == 0 {
			return fmt.Errorf("there are no control-plane backups in %s/%s%s", bucket.Bucket, prefix, cpbackup.Folder)
		}
		if *name == "" {
			*name = backups[0].Name
		}
	} else if *list {
		return errors.New("--list reads the storage; leave out --file")
	}

	if out, _ := exec.CommandContext(ctx, "systemctl", "is-active", "dokd").Output(); strings.TrimSpace(string(out)) == "active" {
		return errors.New("dokd is running: a restore goes onto a server whose dokd has not started (stop it with systemctl stop dokd)")
	}
	if err := emptyDatabase(ctx, cfg.db.url); err != nil {
		return err
	}
	key, err := in.recoveryKey()
	if err != nil {
		return err
	}

	path := *file
	if path == "" {
		fmt.Printf("Downloading %s\n", *name)
		p, err := cpbackup.Download(ctx, bucket, prefix, *name, cfg.dataDir)
		if err != nil {
			return fmt.Errorf("download %s: %w", *name, err)
		}
		path = p
		defer os.Remove(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dir := filepath.Join(cpbackup.WorkDir(cfg.dataDir), "restore")
	_ = os.RemoveAll(dir)
	defer os.RemoveAll(dir)
	fmt.Println("Decrypting and checking it")
	m, err := cpbackup.Extract(f, key, dir)
	if err != nil {
		return err
	}
	fmt.Printf("It was made %s (%s) by dokd %s on %s.\n", m.CreatedAt.Format("2006-01-02 15:04 MST"), m.Trigger, m.DokdVersion, m.Hostname)
	if upgrade.ValidVersion(m.DokdVersion) && upgrade.ValidVersion(version.Version) && upgrade.Newer(version.Version, m.DokdVersion) {
		return fmt.Errorf("the backup is from dokd %s, newer than this one (%s): install that release and restore again (install.sh --version %s --restore)",
			m.DokdVersion, version.Version, m.DokdVersion)
	}
	fmt.Println("Restoring dokd's database, the master key and the cluster CA")
	if err := cpbackup.Restore(ctx, bc.Source, dir, m); err != nil {
		return err
	}
	advertise := splitList(os.Getenv("DOKD_ADVERTISE"))
	_, port, _ := net.SplitHostPort(envOr("DOKD_AGENT_ADDR", ":7443"))
	endpoint := ""
	if len(advertise) > 0 {
		endpoint = net.JoinHostPort(advertise[0], port)
	}
	notes := restoreNotes(m, os.Getenv("DOKD_PUBLIC_URL"), endpoint)
	if err := os.WriteFile(filepath.Join(cfg.dataDir, notesFile), []byte(notes), 0o600); err != nil {
		return err
	}
	fmt.Println("Restored. Start dokd: systemctl start dokd (install.sh --restore does this).")
	fmt.Print(notes)
	return nil
}

// emptyDatabase checks that dokd's database has no tables yet.
func emptyDatabase(ctx context.Context, dbURL string) error {
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("connect to dokd's database: %w", err)
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return errors.New("dokd's database is not empty: a restore goes onto a fresh install, so it overwrites nothing")
	}
	return nil
}

// restoreNotes says what is left to do once the control plane is restored
// onto this server, reached at publicURL and, by the other servers, at
// endpoint.
func restoreNotes(m cpbackup.Manifest, publicURL, endpoint string) string {
	var b strings.Builder
	b.WriteString("\nAfter the restore:\n")
	for _, n := range m.Nodes {
		if n.Hostname == m.Hostname {
			fmt.Fprintf(&b, "- The old control plane's server, %s, shows as offline. Remove it so its apps move to this server:\n"+
				"    dok nodes remove %s\n"+
				"  If databases or files were only on it, this names them first. Add --delete-data to go on without\n"+
				"  them, then restore each from its own backup.\n", n.Hostname, n.ID)
		}
	}
	var others []string
	for _, n := range m.Nodes {
		if n.Hostname != m.Hostname {
			others = append(others, n.Hostname)
		}
	}
	oldHost, _, _ := net.SplitHostPort(m.AgentAddress)
	newHost, _, _ := net.SplitHostPort(endpoint)
	repoint := "    sudo dok-agent repoint --server " + endpoint + " && sudo systemctl restart dok-agent\n"
	switch {
	case len(others) == 0:
	case endpoint == "":
		fmt.Fprintf(&b, "- The other servers (%s) still reach dokd at %s. On each, run dok-agent repoint --server with this server's address.\n",
			strings.Join(others, ", "), m.AgentAddress)
	case oldHost != "" && oldHost == newHost && net.ParseIP(newHost) == nil:
		fmt.Fprintf(&b, "- Point %s at this server. The other servers (%s) reconnect once it does. Any that joined by IP address, or stay offline, need this run on them:\n%s",
			newHost, strings.Join(others, ", "), repoint)
	default:
		fmt.Fprintf(&b, "- The other servers (%s) still reach dokd at %s. Run this on each of them:\n%s",
			strings.Join(others, ", "), m.AgentAddress, repoint)
	}
	if m.PublicURL != "" && publicURL != "" && strings.TrimRight(m.PublicURL, "/") != strings.TrimRight(publicURL, "/") {
		fmt.Fprintf(&b, "- The dashboard moved from %s to %s: update the GitHub App's webhook URL, and dok login --server on your computers.\n",
			m.PublicURL, publicURL)
	}
	moved := slices.DeleteFunc(slices.Clone(m.PanelDomains), func(d string) bool { return "https://"+d == strings.TrimRight(publicURL, "/") })
	if len(moved) > 0 {
		fmt.Fprintf(&b, "- The dashboard also answers at %s: point that at this server. DokForge does so by itself for a domain in your Cloudflare zones.\n",
			strings.Join(moved, " and "))
	}
	b.WriteString("- Control-plane backups go on with the same recovery key.\n")
	return b.String()
}

func printBackups(w io.Writer, backups []cpbackup.Backup) {
	if len(backups) == 0 {
		fmt.Fprintln(w, "No control-plane backups.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tMADE\tSIZE")
	for _, b := range backups {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", b.Name, b.Time.Format("2006-01-02 15:04 MST"), size(b.Size))
	}
	tw.Flush()
}

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f kB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// asker takes what a restore needs from the environment, or asks for it on
// the terminal, which is not stdin under curl | sh.
type asker struct {
	tty *os.File
	r   *bufio.Reader
}

func newAsker() *asker {
	a := &asker{}
	if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		a.tty, a.r = tty, bufio.NewReader(tty)
	}
	return a
}

func (a *asker) close() {
	if a.tty != nil {
		a.tty.Close()
	}
}

// ask returns the environment variable env, or asks with prompt; secret
// input is not shown.
func (a *asker) ask(env, prompt, fallback string, secret bool) (string, error) {
	if v := strings.TrimSpace(os.Getenv(env)); v != "" {
		return v, nil
	}
	if a.tty == nil {
		if fallback != "" {
			return fallback, nil
		}
		return "", fmt.Errorf("set %s: there is no terminal to ask on", env)
	}
	if fallback != "" {
		prompt += " [" + fallback + "]"
	}
	fmt.Fprint(a.tty, prompt+": ")
	var line string
	if secret {
		b, err := term.ReadPassword(int(a.tty.Fd()))
		fmt.Fprintln(a.tty)
		if err != nil {
			return "", err
		}
		line = string(b)
	} else {
		s, err := a.r.ReadString('\n')
		if err != nil && s == "" {
			return "", err
		}
		line = s
	}
	if line = strings.TrimSpace(line); line == "" {
		line = fallback
	}
	return line, nil
}

func (a *asker) storage() (*s3.Client, string, error) {
	if a.tty != nil && os.Getenv("DOKD_RESTORE_ENDPOINT") == "" {
		fmt.Fprintln(a.tty, "The S3 storage the backups are in (Settings → Backups on the old dashboard):")
	}
	endpoint, err := a.ask("DOKD_RESTORE_ENDPOINT", "  Endpoint, such as https://s3.us-east-1.amazonaws.com", "", false)
	if err != nil {
		return nil, "", err
	}
	bucket, err := a.ask("DOKD_RESTORE_BUCKET", "  Bucket", "", false)
	if err != nil {
		return nil, "", err
	}
	region, err := a.ask("DOKD_RESTORE_REGION", "  Region", "us-east-1", false)
	if err != nil {
		return nil, "", err
	}
	prefix, err := a.ask("DOKD_RESTORE_PREFIX", "  Prefix (blank for none)", "-", false)
	if err != nil {
		return nil, "", err
	}
	if prefix == "-" {
		prefix = ""
	}
	pathStyle, err := a.ask("DOKD_RESTORE_PATH_STYLE", "  Path-style URLs, as MinIO and RustFS need (y/n)", "n", false)
	if err != nil {
		return nil, "", err
	}
	access, err := a.ask("DOKD_RESTORE_ACCESS_KEY", "  Access key", "", false)
	if err != nil {
		return nil, "", err
	}
	secret, err := a.ask("DOKD_RESTORE_SECRET_KEY", "  Secret key", "", true)
	if err != nil {
		return nil, "", err
	}
	ps, _ := strconv.ParseBool(strings.NewReplacer("y", "true", "n", "false", "yes", "true", "no", "false").Replace(strings.ToLower(pathStyle)))
	st, err := state.BackupStorage{Endpoint: endpoint, Region: region, Bucket: bucket, Prefix: prefix, PathStyle: ps,
		AccessKey: access, SecretKey: secret}.Normalized()
	if err != nil {
		return nil, "", err
	}
	return &s3.Client{Endpoint: st.Endpoint, Region: st.Region, Bucket: st.Bucket, PathStyle: st.PathStyle,
		AccessKey: st.AccessKey, SecretKey: st.SecretKey, Now: time.Now}, st.Prefix, nil
}

func (a *asker) recoveryKey() (cpbackup.RecoveryKey, error) {
	for range 3 {
		s, err := a.ask("DOKD_RECOVERY_KEY", "The recovery key (DFRK1-…)", "", true)
		if err != nil {
			return cpbackup.RecoveryKey{}, err
		}
		k, err := cpbackup.ParseRecoveryKey(s)
		if err == nil || os.Getenv("DOKD_RECOVERY_KEY") != "" || a.tty == nil {
			return k, err
		}
		fmt.Fprintln(a.tty, err)
	}
	return cpbackup.RecoveryKey{}, cpbackup.ErrBadRecoveryKey
}
