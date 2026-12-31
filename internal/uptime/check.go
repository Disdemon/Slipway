// Package uptime runs Slipway's uptime checks: HTTP, keyword and TCP
// checks of public addresses, from Slipway's servers and from probes that
// run elsewhere. See docs/adr/0041-uptime.md.
package uptime

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/Disdemon/Slipway/internal/tracing"
)

// Kinds of checks.
const (
	KindHTTP    = "http"
	KindKeyword = "keyword"
	KindTCP     = "tcp"
)

// Check is one check to run.
type Check struct {
	ID             int64  `json:"id"`
	Kind           string `json:"kind"`
	Target         string `json:"target"`
	ExpectedStatus int    `json:"expected_status,omitempty"`
	Keyword        string `json:"keyword,omitempty"`
	Interval       int    `json:"interval_seconds"`
	Timeout        int    `json:"timeout_seconds"`
}

// Result is what running a check once found.
type Result struct {
	CheckID     int64     `json:"check_id"`
	At          time.Time `json:"time"`
	OK          bool      `json:"ok"`
	StatusCode  int       `json:"status_code,omitempty"`
	LatencyMS   int       `json:"latency_ms"`
	Error       string    `json:"error,omitempty"`
	CertExpires time.Time `json:"cert_expires,omitzero"`
}

// AgentPrefix starts the user agent of Slipway's own checks. An app that
// sleeps is not woken for them: the agent in front of it answers instead,
// with AsleepHeader. See docs/adr/0070-sleeping-apps.md.
const (
	AgentPrefix  = "Slipway-Uptime/"
	AsleepHeader = "X-Slipway-Asleep"
)

// MaxBody is how much of a body a keyword check reads.
const MaxBody = 1 << 20

// Checker runs checks.
type Checker struct {
	// AllowPrivate lets checks reach loopback and private addresses, for
	// tests. Slipway's servers and probes never set it: a check must not
	// become a way into a server's own network.
	AllowPrivate bool
	// UserAgent is sent with HTTP checks.
	UserAgent string
	// Roots, when set, are the CAs certificates must chain to, for tests;
	// nil is the system's.
	Roots *x509.CertPool
}

// Run runs a check once.
func (c *Checker) Run(ctx context.Context, ch Check) Result {
	timeout := time.Duration(ch.Timeout) * time.Second
	if timeout <= 0 || timeout > time.Minute {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	res := Result{CheckID: ch.ID, At: start.UTC()}
	var err error
	switch ch.Kind {
	case KindHTTP, KindKeyword:
		err = c.http(ctx, ch, &res)
	case KindTCP:
		err = c.tcp(ctx, ch)
	default:
		err = fmt.Errorf("unknown kind of check %q", ch.Kind)
	}
	res.LatencyMS = int(time.Since(start).Milliseconds())
	if err != nil {
		res.Error = describe(err, timeout)
		return res
	}
	res.OK = true
	return res
}

func (c *Checker) dialer() *net.Dialer {
	d := &net.Dialer{}
	if !c.AllowPrivate {
		d.Control = refusePrivate
	}
	return d
}

func (c *Checker) http(ctx context.Context, ch Check, res *Result) error {
	u, err := url.Parse(ch.Target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("the target is not an http or https URL")
	}
	tr := &http.Transport{
		DialContext:         c.dialer().DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{RootCAs: c.Roots, MinVersion: tls.VersionTLS12},
		DisableKeepAlives:   true,
		Proxy:               nil,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("more than 5 redirects")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err == nil {
		tracing.Unrecorded(req)
	}
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	res.StatusCode = resp.StatusCode
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		res.CertExpires = resp.TLS.PeerCertificates[0].NotAfter.UTC()
	}
	if resp.Header.Get(AsleepHeader) != "" {
		return nil // its server is up, and wakes it for a visitor
	}
	switch {
	case ch.ExpectedStatus > 0 && resp.StatusCode != ch.ExpectedStatus:
		return fmt.Errorf("answered %d, not %d", resp.StatusCode, ch.ExpectedStatus)
	case ch.ExpectedStatus == 0 && resp.StatusCode >= 400:
		return fmt.Errorf("answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	if ch.Kind == KindKeyword {
		body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody))
		if err != nil {
			return fmt.Errorf("reading the page: %w", err)
		}
		if !strings.Contains(string(body), ch.Keyword) {
			return fmt.Errorf("the page does not contain %q", ch.Keyword)
		}
	}
	return nil
}

func (c *Checker) tcp(ctx context.Context, ch Check) error {
	if _, _, err := net.SplitHostPort(ch.Target); err != nil {
		return errors.New("the target is not host:port")
	}
	conn, err := c.dialer().DialContext(ctx, "tcp", ch.Target)
	if err != nil {
		return err
	}
	return conn.Close()
}

// errPrivate refuses an address that is not on the public internet.
var errPrivate = errors.New("the address is not on the public internet")

func refusePrivate(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	if !Public(ip) {
		return fmt.Errorf("%w: %s", errPrivate, ip)
	}
	return nil
}

// cgnat is 100.64.0.0/10, shared address space that is never public.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// Public reports whether ip is on the public internet.
func Public(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
}

// describe says why a check failed, in a sentence.
func describe(err error, timeout time.Duration) string {
	var cert *tls.CertificateVerificationError
	var dns *net.DNSError
	switch {
	case errors.Is(err, errPrivate):
		return "refused: the address is not on the public internet"
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return fmt.Sprintf("no answer within %s", timeout)
	case errors.As(err, &cert):
		return "TLS certificate not valid: " + cert.Err.Error()
	case errors.As(err, &dns):
		if dns.IsNotFound {
			return "the domain does not resolve: " + dns.Name
		}
		return "DNS lookup failed: " + dns.Err
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	}
	msg := err.Error()
	var uerr *url.Error
	if errors.As(err, &uerr) {
		msg = uerr.Err.Error()
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
