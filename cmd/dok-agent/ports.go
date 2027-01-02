package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/Disdemon/DokForge/internal/agent"
	"github.com/Disdemon/DokForge/internal/beside"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// portsWait is how long the ports may take to change hands, with the other
// platform's apps starting first if it is turned off.
const portsWait = 10 * time.Minute

// ports has DokForge take ports 80 and 443 from the other platform on this
// server, or give them back, without the dashboard, which is behind them. See
// docs/adr/0124-removing-the-other-platform.md.
func ports(ctx context.Context, args []string, stdout io.Writer, log *slog.Logger) error {
	fs := flag.NewFlagSet("ports", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultDataDir(), "directory for the node identity and state cache")
	if len(args) == 0 || args[0] != beside.AskTake && args[0] != beside.AskBack {
		return errors.New("say dok-agent ports take, or dok-agent ports back")
	}
	what := args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, portsWait)
	defer cancel()
	file := filepath.Join(*dataDir, "beside.json")
	fmt.Fprintln(stdout, "The ports are changing hands. Sites are away for a few seconds.")
	err := beside.Ask(ctx, file, what)
	if errors.Is(err, beside.ErrNotPickedUp) && what == beside.AskBack {
		fmt.Fprintln(stdout, "The agent does not run, so this does it itself.")
		err = portsBack(ctx, *dataDir, file, log)
	}
	if err != nil {
		return err
	}
	if what == beside.AskTake {
		fmt.Fprintln(stdout, "DokForge has ports 80 and 443. Undo it with: dok-agent ports back")
	} else {
		fmt.Fprintln(stdout, "The other platform has ports 80 and 443 again.")
	}
	return nil
}

// portsBack gives the ports back on a server whose agent does not run.
func portsBack(ctx context.Context, dataDir, file string, log *slog.Logger) error {
	platform := os.Getenv("DOK_AGENT_BESIDE")
	if raw, err := os.ReadFile(file); err == nil && platform == "" {
		var s struct {
			Platform string `json:"platform"`
		}
		if err := json.Unmarshal(raw, &s); err == nil {
			platform = s.Platform
		}
	}
	if platform == "" {
		return errors.New("this server is not shared with another platform")
	}
	id, err := agent.LoadIdentity(dataDir)
	if err != nil {
		return err
	}
	d, err := docker.New(os.Getenv("DOCKER_HOST"))
	if err != nil {
		return err
	}
	m, err := beside.New(platform, d, id.NodeID, file, log)
	if err != nil {
		return err
	}
	cs, err := d.ListContainers(ctx, map[string]string{reconcile.LabelManaged: "true", reconcile.LabelProxy: id.NodeID})
	if err != nil {
		return err
	}
	for _, c := range cs {
		if err := d.RemoveContainer(ctx, c.ID); err != nil {
			return err
		}
	}
	return m.GiveBack(ctx)
}
