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

	"github.com/Disdemon/DokForge/internal/mcpserver"
	"github.com/Disdemon/DokForge/internal/version"
)

const mcpUsage = `Usage: dok mcp

Run DokForge's MCP server on stdin and stdout, for an AI agent on this
computer such as Claude Code, Cursor or Claude Desktop. Its tools act with
your dok login, or with $DOK_TOKEN: make the agent a token no wider than it
needs with dok tokens create --read-only or --project.

  claude mcp add dokforge -- dok mcp

Changes an agent makes (restart, roll back, scale, variables, images) become
plans that the team's AI policies decide on; in production a person usually
approves them. See: dok ai policies.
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
		return errors.New("usage: dok mcp")
	}
	if c.token == "" {
		return errors.New("dok mcp needs a sign-in: run dok login, or set DOK_TOKEN")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := &mcpserver.API{Base: c.base, Token: c.token, UserAgent: "dok-mcp/" + version.Get().Version,
		HTTP: &http.Client{Timeout: 3 * time.Minute, Transport: c.http.Transport}}
	who, err := api.WhoAmI(ctx)
	if err != nil {
		return fmt.Errorf("dok mcp: %w", err)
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
