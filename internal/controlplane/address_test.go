package controlplane

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/state/statetest"
)

// asks answers the requests slipd makes to find out whether a domain leads to
// it.
type asks func(*http.Request) (*http.Response, error)

func (f asks) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(code int) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}
}

// dashboardAt makes n1 the server with the dashboard, and the internet answer
// what the test says.
func (h *cloudflareHarness) dashboardAt(installed string, at func(host string) []string, web asks) {
	h.t.Helper()
	h.publicURL = "https://" + installed
	if err := h.store.SetNodeDashboard(h.t.Context(), "n1", installed); err != nil {
		h.t.Fatal(err)
	}
	h.address.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, a := range at(host) {
			out = append(out, netip.MustParseAddr(a))
		}
		if out == nil {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return out, nil
	}
	h.address.client = func(string, []netip.Addr) *http.Client { return &http.Client{Transport: web} }
}

func TestDashboardAddress(t *testing.T) {
	ctx := t.Context()
	h := newCloudflare(t, "n1", "n2")
	works := false
	var points []string
	h.dashboardAt("203-0-113-1.sslip.io", func(string) []string { return points }, func(r *http.Request) (*http.Response, error) {
		if !works {
			return nil, &tls.CertificateVerificationError{Err: errors.New("no certificate yet")}
		}
		h.AddressCheckArrived(strings.TrimPrefix(r.URL.Path, AddressCheckPath))
		return answer(http.StatusNoContent), nil
	})
	one := func(domain string) PanelAddress {
		t.Helper()
		all, err := h.Addresses(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range all.Addresses {
			if a.Domain == domain {
				return a
			}
		}
		return PanelAddress{}
	}

	all, err := h.Addresses(ctx)
	if err != nil || len(all.Addresses) != 1 || !all.Addresses[0].Main || !all.Addresses[0].Installed || all.Node != "n1" || all.Server != "203.0.113.1" || all.Blocked != "" {
		t.Fatalf("as installed: %+v %v", all, err)
	}
	h.token()
	if _, err := h.AddAddress(ctx, "203-0-113-1.sslip.io"); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("the installed one again: %v", err)
	}
	if _, err := h.AddAddress(ctx, " Panel.example.com"); err != nil {
		t.Fatal(err)
	}

	// The server's proxy leads it to slipd, and its record is made.
	if got, err := h.slipwayDomains(ctx); err != nil || !slices.Equal(got, []string{"panel.example.com"}) {
		t.Errorf("slipd's domains: %v %v", got, err)
	}
	h.reconcileDNS(ctx)
	if got := h.f.contents("panel.example.com"); got != "A 203.0.113.1" {
		t.Errorf("records: %q", got)
	}

	// It is not the main one before it works.
	if next := h.lookAtAddresses(ctx); next != addressSoon {
		t.Errorf("looks again in %s", next)
	}
	if a := one("panel.example.com"); a.State != AddressWaiting || !strings.Contains(a.Message, "no DNS record") || a.DNS == nil || a.DNS.State != DNSManaged {
		t.Errorf("no record: %+v", a)
	}
	points = []string{"203.0.113.1"}
	h.lookAtAddresses(ctx)
	if a := one("panel.example.com"); a.State != AddressWaiting || !strings.Contains(a.Message, "certificate is on the way") {
		t.Errorf("no certificate: %+v", a)
	}
	if got := h.PublicURL(); got != "https://203-0-113-1.sslip.io" {
		t.Errorf("main before it works: %s", got)
	}
	works = true
	if next := h.lookAtAddresses(ctx); next != addressInterval {
		t.Errorf("looks again in %s", next)
	}
	if a := one("panel.example.com"); a.State != AddressWorking || !a.Main || a.Message != "" {
		t.Errorf("works: %+v", a)
	}
	if got := h.PublicURL(); got != "https://panel.example.com" {
		t.Errorf("main once it works: %s", got)
	}

	// Both work by themselves, and nothing else is the dashboard's.
	for host, want := range map[string]string{"panel.example.com": "https://panel.example.com", "PANEL.example.com:443": "https://panel.example.com",
		"203-0-113-1.sslip.io": "https://203-0-113-1.sslip.io", "evil.example.com": "", "": ""} {
		if got := h.OwnURL(host); got != want {
			t.Errorf("%q: %q, want %q", host, got, want)
		}
	}
	if got := h.OwnURLs(); !slices.Equal(got, []string{"https://panel.example.com", "https://203-0-113-1.sslip.io"}) {
		t.Errorf("all: %v", got)
	}

	// One that breaks says so, and stays the main one: links in flight lead
	// there. After slipd starts again it is known.
	works = false
	h.now = h.now.Add(time.Hour)
	if next := h.lookAtAddresses(ctx); next != addressLater {
		t.Errorf("looks again in %s", next)
	}
	if a := one("panel.example.com"); a.State != AddressFailing || !a.Main {
		t.Errorf("broke: %+v", a)
	}
	h.address.list = nil
	if err := h.loadAddresses(ctx); err != nil || h.PublicURL() != "https://panel.example.com" {
		t.Errorf("after a start: %s %v", h.PublicURL(), err)
	}

	// Somebody chooses: an address that slipd cannot reach itself too. One that
	// works later does not take over.
	if _, err := h.AddAddress(ctx, "slip.other.org"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.UseAddress(ctx, "203-0-113-1.sslip.io"); err != nil || h.PublicURL() != "https://203-0-113-1.sslip.io" {
		t.Errorf("the installed one: %s %v", h.PublicURL(), err)
	}
	works = true
	h.lookAtAddresses(ctx)
	if got := h.PublicURL(); got != "https://203-0-113-1.sslip.io" {
		t.Errorf("one took over: %s", got)
	}
	if _, err := h.UseAddress(ctx, "slip.other.org"); err != nil || h.PublicURL() != "https://slip.other.org" {
		t.Errorf("use it anyway: %s %v", h.PublicURL(), err)
	}
	if _, err := h.UseAddress(ctx, "nope.example.com"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("one it does not have: %v", err)
	}

	// Without it, the installed one is the main one, and the record goes.
	for _, d := range []string{"slip.other.org", "panel.example.com"} {
		if _, err := h.RemoveAddress(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	h.reconcileDNS(ctx)
	if got := h.f.contents("panel.example.com"); got != "" || h.PublicURL() != "https://203-0-113-1.sslip.io" {
		t.Errorf("removed: records %q, main %s", got, h.PublicURL())
	}
	h.statusWG.Wait()

	// A dashboard no server leads to cannot have a domain.
	if err := h.store.SetNodeDashboard(ctx, "n1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AddAddress(ctx, "panel.example.com"); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "No server's proxy") {
		t.Errorf("no server leads here: %v", err)
	}
}

// What is missing is said in a way people can act on.
func TestWhyAddressDoesNotWork(t *testing.T) {
	ctx := t.Context()
	h := newCloudflare(t, "n1")
	here, cloudflares, other := []string{"203.0.113.1"}, []string{"104.16.0.1"}, []string{"198.51.100.9"}
	refused := &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	for _, c := range []struct {
		name string
		at   []string
		code int
		err  error
		want string
	}{
		{"no record", nil, 0, nil, "no DNS record"},
		{"another server", other, 0, refused, "points at 198.51.100.9, which is not this server"},
		{"another site", other, 200, nil, "Something else answers there, at 198.51.100.9 (HTTP 200)"},
		{"no certificate", here, 0, &tls.CertificateVerificationError{Err: errors.New("x")}, "certificate is on the way"},
		{"no certificate at all", here, 0, tls.AlertError(80), "certificate is on the way"},
		{"ports closed", here, 0, refused, "Open ports 80 and 443"},
		{"Cloudflare cannot reach it", cloudflares, 522, nil, "does not reach this server (error 522)"},
		{"Cloudflare asks for a captcha", cloudflares, 403, nil, "answered by itself (HTTP 403)"},
		{"Cloudflare says nothing", cloudflares, 0, refused, "did not answer in time"},
	} {
		h.dashboardAt("203-0-113-1.sslip.io", func(string) []string { return c.at }, func(*http.Request) (*http.Response, error) {
			if c.err != nil {
				return nil, c.err
			}
			return answer(c.code), nil
		})
		if ok, why := h.leadsHere(ctx, "panel.example.com"); ok || !strings.Contains(why, c.want) {
			t.Errorf("%s: %v %q, want %q", c.name, ok, why, c.want)
		}
	}
	if h.AddressCheckArrived("made-up") || len(h.address.asked) != 0 {
		t.Errorf("a word nobody asked with, or words left over: %v", h.address.asked)
	}
}

// Webhooks follow the main address, and none is added twice.
func TestWebhooksFollowTheAddress(t *testing.T) {
	ctx := t.Context()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	gh := &fakeGitHub{t: t, key: key, hook: "https://slip.example.com" + AppHookPath}
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cp, err := New(Config{DataDir: t.TempDir(), Hosts: []string{"127.0.0.1"}, AgentEndpoint: "panel.example.com:7443",
		PublicURL: "https://slip.example.com", GitHubAPI: gh.serve().URL, Now: func() time.Time { return now }}, statetest.Open(t))
	if err != nil {
		t.Fatal(err)
	}
	form, err := cp.GitHubManifest(ctx, "https://slip.example.com", "", false)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(form.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.GitHubConnect(ctx, "good", u.Query().Get("state")); err != nil {
		t.Fatal(err)
	}
	if err := cp.store.AddPanelAddress(ctx, "panel.example.com", now); err != nil {
		t.Fatal(err)
	}
	use := func(domain, want string) {
		t.Helper()
		if _, err := cp.UseAddress(ctx, domain); err != nil {
			t.Fatal(err)
		}
		cp.statusWG.Wait()
		gh.mu.Lock()
		defer gh.mu.Unlock()
		if gh.hook != want {
			t.Errorf("with %s GitHub delivers to %s, want %s", domain, gh.hook, want)
		}
	}
	use("panel.example.com", "https://panel.example.com"+AppHookPath)
	use("slip.example.com", "https://slip.example.com"+AppHookPath)
	// One that leads somewhere else, such as a relay, is left alone.
	gh.hook = "https://relay.example.org/github"
	use("panel.example.com", "https://relay.example.org/github")
	// GitHub not answering is said, for deliveries still go to the old one.
	gh.hook = "https://slip.example.com" + AppHookPath
	gh.hookDown = true
	use("slip.example.com", gh.hook)
	all, err := cp.Addresses(ctx)
	if err != nil || !strings.Contains(all.Hooks, "https://slip.example.com"+AppHookPath) {
		t.Errorf("hooks: %q %v", all.Hooks, err)
	}
	if b, _ := json.Marshal(all); strings.Contains(string(b), webhookSecret) {
		t.Errorf("the secret leaks: %s", b)
	}
}
