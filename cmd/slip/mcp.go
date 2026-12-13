package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Disdemon/Slipway/internal/mcpserver"
	"github.com/Disdemon/Slipway/internal/version"
)

const mcpUsage = `Usage: slip mcp

Run Slipway's MCP server on stdin and stdout, for an AI agent on this
computer such as Claude Code, Cursor or Claude Desktop. Its tools act with
your slip login, or with $SLIP_TOKEN: make the agent a token no wider than it
needs with slip tokens create --read-only or --project.

  claude mcp add slipway -- slip mcp

Changes an agent makes (restart, roll back, scale, variables, images) become
plans that the team's AI policies decide on; in production a person usually
approves them. See: slip ai policies.
`

// mcpCommand serves MCP over stdio until the client goes away.
func mcpCommand(c *client, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, mcpUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("usage: slip mcp")
	}
	if c.token == "" {
		return errors.New("slip mcp needs a sign-in: run slip login, or set SLIP_TOKEN")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := &mcpserver.API{Base: c.base, Token: c.token, UserAgent: "slip-mcp/" + version.Get().Version,
		HTTP: &http.Client{Timeout: 3 * time.Minute, Transport: c.http.Transport}}
	who, err := api.WhoAmI(ctx)
	if err != nil {
		return fmt.Errorf("slip mcp: %w", err)
	}
	server := mcpserver.New(api, who, mcpserver.Options{Version: version.Get().Version, DashboardURL: c.base})
	err = server.Run(ctx, &mcp.IOTransport{Reader: io.NopCloser(stdin), Writer: nopWriteCloser{stdout}})
	if errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
