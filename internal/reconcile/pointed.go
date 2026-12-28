package reconcile

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A domain is often here before it points here, as when a whole server moves
// in (ADR-104). Caddy cannot get its certificate until then, and tries ever
// less often: every six hours after a day. So the agent watches the addresses
// of the domains without one, and has Caddy start over when they change.

const (
	pointedEvery = time.Minute
	// restartEvery is how long at least between two of these reloads: some
	// names have other addresses at every look.
	restartEvery = 10 * time.Minute
)

// pointedWatch is what WatchDomains remembers between two looks.
type pointedWatch struct {
	seen      map[string]string // the addresses of each domain without a certificate
	restarted time.Time
	// Tests replace these.
	hasCertificate func(ctx context.Context, domain string) (has, known bool)
	lookup         func(ctx context.Context, domain string) ([]netip.Addr, error)
}

// WatchDomains looks every minute whether a domain that waits for its
// certificate points somewhere else than before, until ctx ends.
func (p *Proxy) WatchDomains(ctx context.Context) {
	w := &pointedWatch{hasCertificate: p.hasCertificate, lookup: func(ctx context.Context, domain string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", domain)
	}}
	tick := time.NewTicker(pointedEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if domains := p.domains.Load(); domains != nil && w.look(ctx, *domains, time.Now()) {
			p.startOver.Store(true)
		}
	}
}

// look reports whether Caddy should start over.
func (w *pointedWatch) look(ctx context.Context, domains []string, now time.Time) bool {
	next := map[string]string{}
	var changed bool
	for _, d := range domains {
		before, looked := w.seen[d]
		has, known := w.hasCertificate(ctx, d)
		if known && has {
			continue
		}
		if !known { // the proxy does not answer just now
			if looked {
				next[d] = before
			}
			continue
		}
		at, ok := w.addresses(ctx, d)
		switch {
		case !ok:
			at = before
		case !looked, at == before:
		case now.Sub(w.restarted) < restartEvery:
			at = before // so that a later look still sees the change
		default:
			changed = true
		}
		if ok || looked {
			next[d] = at
		}
	}
	w.seen = next
	if changed {
		w.restarted = now
	}
	return changed
}

// addresses returns where a domain points, empty for nowhere; ok is false if
// that could not be found out.
func (w *pointedWatch) addresses(ctx context.Context, domain string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	ips, err := w.lookup(ctx, domain)
	var missing *net.DNSError
	if err != nil && !(errors.As(err, &missing) && missing.IsNotFound) {
		return "", false
	}
	var out []string
	for _, ip := range ips {
		out = append(out, ip.Unmap().String())
	}
	slices.Sort(out)
	return strings.Join(out, " "), true
}

// hasCertificate asks the proxy for a domain's certificate; known is false
// when the proxy cannot be reached.
func (p *Proxy) hasCertificate(ctx context.Context, domain string) (has, known bool) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	host := "127.0.0.1"
	if len(p.Addresses) > 0 {
		host = p.Addresses[0]
	}
	port := p.HTTPSPort
	if port == 0 {
		port = 443
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return false, false
	}
	defer conn.Close()
	// Whether there is one is the question, not whether to trust it.
	err = tls.Client(conn, &tls.Config{ServerName: domain, InsecureSkipVerify: true}).HandshakeContext(ctx)
	// Caddy refuses the handshake for a name it has no certificate for.
	var refused tls.AlertError
	var op *net.OpError
	if err != nil && !errors.As(err, &refused) && !(errors.As(err, &op) && op.Op == "remote error") {
		return false, false
	}
	return err == nil, true
}

// waitFor remembers the domains whose certificates Caddy gets itself.
func (p *Proxy) waitFor(desired Desired) {
	var out []string
	for _, r := range desired.Routes {
		d := strings.ToLower(r.GetDomain())
		if !strings.Contains(d, "*") && !slices.ContainsFunc(desired.NoCertificates, func(n string) bool { return strings.EqualFold(n, d) }) {
			out = append(out, d)
		}
	}
	for _, d := range desired.StatusDomains {
		out = append(out, strings.ToLower(d))
	}
	slices.Sort(out)
	out = slices.Compact(out)
	p.domains.Store(&out)
}
