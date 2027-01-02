package reconcile

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestCaddyStartsOverWhenADomainPointsHere(t *testing.T) {
	now := time.Now()
	at := map[string][]netip.Addr{}
	certified, up := map[string]bool{"old.example.com": true}, true
	var fails bool
	w := &pointedWatch{
		hasCertificate: func(_ context.Context, d string) (bool, bool) { return certified[d], up },
		lookup: func(_ context.Context, d string) ([]netip.Addr, error) {
			if fails {
				return nil, errors.New("no answer")
			}
			if len(at[d]) == 0 {
				return nil, &net.DNSError{IsNotFound: true}
			}
			return at[d], nil
		},
	}
	point := func(d string, addrs ...string) {
		at[d] = nil
		for _, a := range addrs {
			at[d] = append(at[d], netip.MustParseAddr(a))
		}
	}
	look := func(want bool, what string) {
		t.Helper()
		now = now.Add(time.Minute)
		if got := w.look(t.Context(), []string{"old.example.com", "new.example.com"}, now); got != want {
			t.Errorf("%s: started over %v, want %v", what, got, want)
		}
	}
	point("new.example.com", "198.51.100.1", "198.51.100.2")
	look(false, "first look")
	point("new.example.com", "198.51.100.2", "198.51.100.1")
	point("old.example.com", "198.51.100.9")
	look(false, "the same in another order, and one with a certificate")
	fails = true
	look(false, "a failed lookup")
	fails, up = false, false
	look(false, "the proxy is away")
	up = true
	point("new.example.com", "203.0.113.7")
	look(true, "points here now")
	look(false, "nothing new")
	point("new.example.com")
	look(false, "too soon after the last time")
	now = now.Add(restartEvery)
	look(true, "that change, later")
	certified["new.example.com"] = true
	point("new.example.com", "203.0.113.7")
	now = now.Add(restartEvery)
	look(false, "it has its certificate")
}

func TestProxyStartsOverOnce(t *testing.T) {
	h := newProxyHarness(t)
	h.route("shop.example.com", "*.example.com", "tunnel.example.com")
	h.desired.NoCertificates = []string{"tunnel.example.com", "pages.example.com"}
	h.desired.StatusDomains = []string{"status.example.com", "pages.example.com"}
	pass := func(reloads int) {
		t.Helper()
		if err := h.p.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if h.loader.reloads != reloads {
			t.Errorf("%d reloads, want %d", h.loader.reloads, reloads)
		}
	}
	pass(0)
	if got := *h.p.domains.Load(); !slices.Equal(got, []string{"shop.example.com", "status.example.com"}) {
		t.Errorf("watches %v", got)
	}
	pass(0)
	h.p.startOver.Store(true)
	pass(1)
	pass(1)
	// One that fails is tried again.
	h.p.startOver.Store(true)
	h.loader.failures = 1
	if err := h.p.Reconcile(t.Context()); err == nil {
		t.Error("no error")
	}
	pass(2)
}

func TestHasCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	port := func(a net.Addr) int {
		_, p, _ := net.SplitHostPort(a.String())
		n, _ := strconv.Atoi(p)
		return n
	}
	p := &Proxy{HTTPSPort: port(srv.Listener.Addr())}
	if has, known := p.hasCertificate(t.Context(), "example.com"); !has || !known {
		t.Errorf("with a certificate: %v, %v", has, known)
	}
	srv.Close()
	if _, known := p.hasCertificate(t.Context(), "example.com"); known {
		t.Error("a closed port says something about the certificate")
	}

	// A server without one for the name refuses, as Caddy does.
	refusing := httptest.NewUnstartedServer(http.NotFoundHandler())
	refusing.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return nil, errors.New("no certificate available")
	}}
	refusing.StartTLS()
	defer refusing.Close()
	p.HTTPSPort = port(refusing.Listener.Addr())
	if has, known := p.hasCertificate(t.Context(), "example.com"); has || !known {
		t.Errorf("without one: %v, %v", has, known)
	}
}
