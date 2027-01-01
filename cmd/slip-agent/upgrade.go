package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/agent"
	"github.com/Disdemon/Slipway/internal/upgrade"
	"github.com/Disdemon/Slipway/internal/version"
)

// upgrader answers slipd's upgrade requests. See
// docs/adr/0029-self-upgrade.md.
type upgrader struct {
	agent   *agent.Agent
	dataDir string
	log     *slog.Logger
	// exit stops the agent once its reply is sent, so systemd starts the
	// new binary.
	exit func()
}

func (u *upgrader) handle(ctx context.Context, req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
	ok := &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_Upgrade{Upgrade: &agentv1.UpgradeAgentReply{}}}
	fail := func(err error) *agentv1.ReplyRequest {
		u.log.Error("agent upgrade", "err", err)
		return &agentv1.ReplyRequest{Error: err.Error()}
	}
	if f := req.GetFinishUpgrade(); f != nil {
		if f.GetKeep() {
			upgrade.Confirm(ctx, u.dataDir)
			u.log.Info("agent upgrade confirmed", "version", version.Version)
			return ok
		}
		u.log.Warn("slipd asked to put the old agent back")
		if err := upgrade.RollBackNow(ctx, u.dataDir); err != nil {
			return fail(fmt.Errorf("start the rollback: %w", err))
		}
		return ok
	}
	r := req.GetUpgrade()
	if why := upgrade.AgentReady(); why != "" {
		return fail(errors.New(why))
	}
	if r.GetVersion() == version.Version {
		return ok
	}
	path, err := u.download(ctx, r)
	if err != nil {
		return fail(err)
	}
	defer os.Remove(path)
	within := time.Duration(r.GetConfirmWithinSeconds()) * time.Second
	if within < time.Minute {
		within = 5 * time.Minute
	}
	if err := upgrade.InstallAgent(ctx, u.dataDir, version.Version, r.GetVersion(), path, within); err != nil {
		return fail(err)
	}
	u.log.Info("agent upgraded; restarting", "from", version.Version, "to", r.GetVersion())
	go func() {
		// Give the reply time to go out.
		time.Sleep(2 * time.Second)
		u.exit()
	}()
	return ok
}

// clearDownloads removes the binaries of upgrades that were cut off while they
// were fetched. It has to come before this agent fetches one.
func clearDownloads(dataDir string) {
	left, _ := filepath.Glob(filepath.Join(dataDir, "slip-agent-*.new"))
	for _, name := range left {
		_ = os.Remove(name)
	}
}

// download fetches the new binary from slipd and checks it.
func (u *upgrader) download(ctx context.Context, r *agentv1.UpgradeAgentRequest) (string, error) {
	f, err := os.CreateTemp(u.dataDir, "slip-agent-*.new")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	err = u.agent.AgentBinary(ctx, r.GetVersion(), runtime.GOARCH, io.MultiWriter(f, h))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	fail := func(err error) (string, error) {
		os.Remove(f.Name())
		return "", err
	}
	if err != nil {
		return fail(fmt.Errorf("download slip-agent %s: %w", r.GetVersion(), err))
	}
	if hex.EncodeToString(h.Sum(nil)) != r.GetSha256() {
		return fail(fmt.Errorf("slip-agent %s does not match its checksum; not installing it", r.GetVersion()))
	}
	if err := os.Chmod(f.Name(), 0o755); err != nil {
		return fail(err)
	}
	return f.Name(), nil
}

// exitSelf stops the agent the way systemctl stop would.
func exitSelf() {
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(syscall.SIGTERM)
	}
}

// upgradeGuard runs, as the old binary, when slipd has not confirmed a new
// agent in time: it puts itself back and restarts the agent.
func upgradeGuard(ctx context.Context, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("upgrade-guard", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultDataDir(), "the agent's data directory")
	wait := fs.Duration("wait", 0, "how long slipd still has to confirm the new agent")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rolled, err := upgrade.Guard(ctx, filepath.Clean(*dataDir), *wait)
	if rolled {
		logger.Warn("the agent upgrade was not confirmed; put the old agent back", "version", version.Version)
	}
	return err
}
