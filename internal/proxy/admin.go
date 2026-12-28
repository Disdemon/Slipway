package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Admin talks to a Caddy admin API listening on a Unix socket.
type Admin struct {
	http *http.Client
}

// NewAdmin returns a client for the admin API at socketPath on this host.
func NewAdmin(socketPath string) *Admin {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
		DisableKeepAlives: true,
	}
	return &Admin{http: &http.Client{Transport: transport, Timeout: 30 * time.Second}}
}

// Load replaces Caddy's whole configuration, and Caddy keeps the old one if
// the new one fails. Even a change to one route restarts every app: Caddy
// binds new sockets and closes the old ones once the new configuration
// runs. Open connections finish on the old servers; connections still
// waiting to be accepted survive only where the kernel moves them to the new
// socket, which the agent turns on for the proxy (see reconcile.Proxy).
// Requests HTTP/1.1 clients send just as the old servers shut down are
// dropped, so the agent does not reload to move a domain to other
// containers: Caddy looks those up (see Resolver).
func (a *Admin) Load(ctx context.Context, config []byte) error {
	return a.load(ctx, config, false)
}

// Reload is Load, but Caddy starts over even if it runs config already. It
// then asks for the certificates it is missing at once, in place of at the
// end of a wait that grows to six hours.
func (a *Admin) Reload(ctx context.Context, config []byte) error {
	return a.load(ctx, config, true)
}

func (a *Admin) load(ctx context.Context, config []byte, again bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://caddy/load", bytes.NewReader(config))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if again {
		req.Header.Set("Cache-Control", "must-revalidate")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("caddy admin: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		return fmt.Errorf("caddy refused the configuration: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}
