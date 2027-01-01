package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/upgrade"
)

// envFile is where install.sh keeps slipd's settings.
const envFile = "/etc/slipway/slipd.env"

const upgradeUsage = `usage:
  slipd upgrade [--version vX.Y.Z] [--binaries DIR [--unsigned]] [--skip-backup]
                [--allow-downgrade]
      Upgrade slipd to a release (the latest without --version), then the
      servers' agents in waves. Nothing is installed unless the release's
      signature checks out. If the new slipd is not healthy, the old one
      and its database are put back. --binaries takes the release from a
      folder instead of GitHub; --unsigned accepts a folder without a
      signature, such as one made by deploy/build-release.sh. With
      control-plane backups on, it backs up first, unless --skip-backup.
      A release older than the running one needs --allow-downgrade; an older
      slipd refuses a database a newer one has migrated, and is rolled back.
  slipd upgrade status
      Show the last upgrade.
  slipd upgrade undo [--yes]
      Put the slipd before the last upgrade back, with its database as it was
      then. What changed in Slipway since is lost; your apps keep running.
`

// runUpgrade is `slipd upgrade`. See docs/adr/0029-self-upgrade.md.
func runUpgrade(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	loadEnvFile(envFile)
	if len(args) > 0 {
		switch args[0] {
		case "apply":
			return upgradeApply(ctx, args[1:])
		case "postgres-image":
			// The older slipd that upgrades to this one asks.
			fmt.Println(upgrade.PostgresImage)
			return nil
		}
	}
	fs := flag.NewFlagSet("slipd upgrade", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), upgradeUsage) }
	to := fs.String("version", "", "the release to upgrade to, such as v1.2.3; the latest when empty")
	binaries := fs.String("binaries", "", "a folder with the release's binaries and SHA256SUMS, instead of downloading")
	dataDir := fs.String("data-dir", envOr("SLIPD_DATA_DIR", defaultDataDir()), "slipd's data directory (env SLIPD_DATA_DIR)")
	addr := fs.String("addr", envOr("SLIPD_ADDR", "127.0.0.1:7070"), "slipd's API address (env SLIPD_ADDR)")
	skipBackup := fs.Bool("skip-backup", false, "upgrade without backing up the control plane first")
	unsigned := fs.Bool("unsigned", false, "with --binaries, accept a folder without a signature: binaries you built yourself")
	downgrade := fs.Bool("allow-downgrade", false, "accept a release older than the running one")
	yes := fs.Bool("yes", false, "with undo, do not stop to say what is lost")
	var db dbConfig
	db.register(fs)
	var masterKey string
	masterKeyFlag(fs, &masterKey)
	if err := fs.Parse(args); err != nil {
		return err
	}
	undo := fs.Arg(0) == "undo"
	if undo {
		// Flags may follow the word too.
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return err
		}
	}
	if fs.Arg(0) == "status" {
		st, err := upgrade.ReadStatus(*dataDir)
		if err != nil {
			return err
		}
		if st == nil {
			fmt.Println("slipd has not been upgraded here.")
			return nil
		}
		printStatus(os.Stdout, st)
		return nil
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return fmt.Errorf("unknown argument %q", fs.Arg(0))
	}
	cfg := config{apiAddr: *addr, dataDir: *dataDir, db: db, masterKey: masterKey}
	ucfg := upgradeConfig(cfg, false)
	if ucfg.Blocked != "" {
		return errors.New(ucfg.Blocked)
	}
	host, _ := os.Hostname()
	plan := ucfg.Plan
	plan.DataDir = *dataDir
	if undo {
		return upgradeUndo(ctx, plan, "slipd upgrade undo on "+host, *yes)
	}
	if out, _ := exec.CommandContext(ctx, "systemctl", "is-active", ucfg.Plan.Unit).Output(); strings.TrimSpace(string(out)) != "active" {
		return fmt.Errorf("the %s unit is not running; start it first (systemctl start %s)", ucfg.Plan.Unit, ucfg.Plan.Unit)
	}
	from, err := (upgrade.HostSystem{}).Version(ctx, ucfg.Plan.VersionURL)
	if err != nil {
		return fmt.Errorf("ask the running slipd for its version: %w", err)
	}
	if st, err := upgrade.ReadStatus(*dataDir); err == nil && st != nil && upgrade.Active(st.State) {
		return fmt.Errorf("an upgrade is already under way (%s); see slipd upgrade status", st.State)
	}
	if *unsigned && *binaries == "" {
		return errors.New("--unsigned goes with --binaries; a download is always checked")
	}
	src := ucfg.Source
	src.Dir, src.Unsigned = *binaries, *unsigned
	st := &upgrade.Status{ID: upgrade.NewID(), From: from, To: *to, StartedBy: "slipd upgrade on " + host, StartedAt: time.Now()}
	last := ""
	var backup func(context.Context) error
	if !*skipBackup && backupConfig(cfg).Blocked == "" {
		backup = backupBeforeUpgrade(cfg)
	}
	err = upgrade.Start(ctx, upgrade.Prepare{
		Source: src, Version: *to, AllowDowngrade: *downgrade, Plan: plan, From: from, Backup: backup,
		Progress: func(st *upgrade.Status) {
			if st.Step != last && st.Step != "" {
				fmt.Println(st.Step)
				last = st.Step
			}
		},
	}, st)
	if err != nil {
		return err
	}
	return follow(ctx, *dataDir, st.ID, os.Stdout)
}

// upgradeUndo goes back to the slipd before the last upgrade.
func upgradeUndo(ctx context.Context, plan upgrade.Plan, by string, yes bool) error {
	u, err := upgrade.CanUndo(ctx, plan)
	if err != nil {
		return err
	}
	fmt.Printf("This puts slipd %s back in place of %s, with its database as it was at %s.\n", u.From, u.To, u.SavedAt.Format("2006-01-02 15:04"))
	fmt.Println("Everything changed in Slipway since then is lost: projects, settings, deploys, members. Your apps keep running.")
	if !yes {
		return errors.New("nothing was changed; to do this, run: sudo slipd upgrade undo --yes")
	}
	st, err := upgrade.Undo(ctx, plan, by, nil)
	if err != nil {
		return err
	}
	if st, err = followTo(ctx, plan.DataDir, st.ID, os.Stdout); err != nil {
		return err
	}
	if st.State != upgrade.StateRolledBack {
		return errors.New("slipd was not put back")
	}
	fmt.Println("Servers that run a newer agent than slipd keep working. To put them back too: slip upgrade servers")
	return nil
}

// follow prints an upgrade's steps until it is over.
func follow(ctx context.Context, dataDir, id string, w io.Writer) error {
	st, err := followTo(ctx, dataDir, id, w)
	if err == nil && st.State != upgrade.StateDone {
		err = errors.New("the upgrade did not finish")
	}
	return err
}

// followTo is follow, and returns how the upgrade ended.
func followTo(ctx context.Context, dataDir, id string, w io.Writer) (*upgrade.Status, error) {
	seen := map[string]bool{}
	deadline := time.Now().Add(45 * time.Minute)
	for {
		st, err := upgrade.ReadStatus(dataDir)
		if err == nil && st != nil && st.ID == id {
			if st.Step != "" && !seen["step:"+st.Step] {
				seen["step:"+st.Step] = true
				fmt.Fprintln(w, st.Step)
			}
			for _, s := range st.Servers {
				key := s.NodeID + ":" + s.State
				if s.State != upgrade.ServerWaiting && !seen[key] {
					seen[key] = true
					fmt.Fprintf(w, "  %s: %s%s\n", s.Hostname, strings.ReplaceAll(s.State, "_", " "), suffix(s.Message))
				}
			}
			if !upgrade.Active(st.State) {
				// What comes next may be another upgrade.
				for i := 0; i < 30 && !upgrade.Tidied(dataDir) && ctx.Err() == nil; i++ {
					time.Sleep(time.Second)
				}
				printStatus(w, st)
				return st, nil
			}
		}
		if time.Now().After(deadline) {
			return nil, errors.New("the upgrade has not finished after 45 minutes; see slipd upgrade status and journalctl -u slipd -u slipd-upgrade")
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("stopped following; the upgrade goes on (slipd upgrade status)")
		case <-time.After(time.Second):
		}
	}
}

func suffix(msg string) string {
	if msg == "" {
		return ""
	}
	return ": " + msg
}

func printStatus(w io.Writer, st *upgrade.Status) {
	from := st.From
	if from == "" {
		from = "the servers"
	}
	fmt.Fprintf(w, "Upgrade of %s to %s: %s%s\n", from, st.To, strings.ReplaceAll(st.State, "_", " "), suffix(st.Message))
	if st.Step != "" {
		fmt.Fprintln(w, "  now:", st.Step)
	}
	for _, s := range st.Servers {
		fmt.Fprintf(w, "  %-24s %s%s\n", s.Hostname, strings.ReplaceAll(s.State, "_", " "), suffix(s.Message))
	}
}

// upgradeApply is `slipd upgrade apply`, which systemd runs apart from
// slipd: it replaces slipd, and puts it back if the new one is not healthy.
// Cut off by a reboot, it runs again when the server is back.
func upgradeApply(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("slipd upgrade apply", flag.ContinueOnError)
	planPath := fs.String("plan", "", "the plan slipd wrote")
	if err := fs.Parse(args); err != nil {
		return err
	}
	plan, err := upgrade.ReadPlan(*planPath)
	if err != nil {
		return fmt.Errorf("read the plan: %w", err)
	}
	st := upgrade.Apply(ctx, plan, upgrade.HostSystem{Log: os.Stdout}, os.Stdout)
	if st.State == upgrade.StateUpgrading || st.State == upgrade.StateRollingBack {
		// An error has systemd run this again, unless it is the one stopping it.
		return errors.New("the upgrade is cut off")
	}
	return nil
}

// upgradeConfig is how this slipd upgrades itself. daemon is set for slipd
// itself, which must run under systemd to stop and start itself; `slipd
// upgrade`, run by hand, checks the unit instead.
func upgradeConfig(cfg config, daemon bool) controlplane.UpgradeConfig {
	binary, _ := os.Executable()
	if b, err := filepath.EvalSymlinks(binary); err == nil {
		binary = b
	}
	scheme := "http"
	if cfg.tlsCert != "" {
		scheme = "https"
	}
	host, port, _ := net.SplitHostPort(cfg.apiAddr)
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	uc := controlplane.UpgradeConfig{
		Source: upgrade.Source{
			API:    os.Getenv("SLIPD_RELEASES_API_URL"),
			Web:    os.Getenv("SLIPD_RELEASES_URL"),
			Verify: releaseVerifier(filepath.Join(cfg.dataDir, "sigstore")).Verify,
		},
		Plan: upgrade.Plan{
			Binary:        binary,
			Unit:          envOr("SLIPD_SYSTEMD_UNIT", "slipd"),
			VersionURL:    scheme + "://" + net.JoinHostPort(host, port) + "/api/v1/version",
			DatabaseURL:   cfg.db.url,
			PostgresImage: envOr("SLIPD_UPGRADE_POSTGRES_IMAGE", ownPostgres()),
		},
		CheckReleases: !strings.EqualFold(os.Getenv("SLIPD_UPDATE_CHECK"), "off"),
	}
	switch {
	case runtime.GOOS != "linux":
		uc.Blocked = "slipd upgrades itself on Linux servers set up with install.sh"
	case cfg.db.devPostgres || cfg.db.url == "":
		uc.Blocked = "slipd runs on its private development database; upgrades need a server set up with install.sh"
	case daemon && os.Getenv("INVOCATION_ID") == "":
		uc.Blocked = "slipd does not run under systemd, so it cannot restart itself; set it up with install.sh"
	}
	if uc.Blocked == "" {
		if _, err := exec.LookPath("systemd-run"); err != nil {
			uc.Blocked = "the server has no systemd-run; upgrade slipd by running install.sh again"
		}
	}
	return uc
}

// ownPostgres is the image to save and restore slipd's database with.
var ownPostgres = sync.OnceValue(func() string {
	if runtime.GOOS != "linux" {
		return upgrade.PostgresImage
	}
	return upgrade.RunningPostgres(context.Background())
})

// loadEnvFile sets the variables of an env file that are not set already,
// so `sudo slipd upgrade` finds slipd's settings.
func loadEnvFile(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if _, set := os.LookupEnv(k); !set {
			_ = os.Setenv(k, v)
		}
	}
}
