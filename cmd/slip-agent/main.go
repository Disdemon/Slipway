// Command slip-agent runs on every node. It dials out to slipd (no inbound
// ports), fetches the signed desired state for the node and reconciles the
// containers, edge proxy and mesh on that node to match it.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Disdemon/Slipway/internal/reconcile"
	"github.com/Disdemon/Slipway/internal/version"
)

func main() {
	controlPlane := flag.String("control-plane", os.Getenv("SLIP_CONTROL_PLANE"), "URL of the slipd control plane (env SLIP_CONTROL_PLANE)")
	interval := flag.Duration("interval", reconcile.DefaultInterval, "time between reconcile passes")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()

	if *showVersion {
		os.Stdout.WriteString("slip-agent " + version.Get().String() + "\n")
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("slip-agent starting", "control_plane", *controlPlane, "interval", *interval, "version", version.Version)

	// Placeholder pass until the desired-state client and Docker driver land.
	pass := reconcile.ReconcilerFunc(func(context.Context) error {
		logger.Debug("reconcile pass: no desired state yet")
		return nil
	})
	reconcile.Run(ctx, *interval, pass, func(err error) {
		logger.Warn("reconcile pass failed", "err", err)
	})

	logger.Info("slip-agent stopped")
}
