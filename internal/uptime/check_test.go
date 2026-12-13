package uptime

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChecker(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = io.WriteString(w, "all systems go")
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/slow":
			time.Sleep(2 * time.Second)
		default:
			http.Error(w, "nope", http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	c := &Checker{AllowPrivate: true, UserAgent: "test", Roots: roots}
	ctx := context.Background()
	host := strings.TrimPrefix(srv.URL, "https://")
	for _, tc := range []struct {
		name  string
		check Check
		ok    bool
		err   string
	}{
		{"ok", Check{Kind: KindHTTP, Target: srv.URL + "/ok"}, true, ""},
		{"redirect", Check{Kind: KindHTTP, Target: srv.URL + "/moved"}, true, ""},
		{"503", Check{Kind: KindHTTP, Target: srv.URL + "/down"}, false, "503"},
		{"expected 503", Check{Kind: KindHTTP, Target: srv.URL + "/down", ExpectedStatus: 503}, true, ""},
		{"expected 204", Check{Kind: KindHTTP, Target: srv.URL + "/ok", ExpectedStatus: 204}, false, "not 204"},
		{"keyword", Check{Kind: KindKeyword, Target: srv.URL + "/ok", Keyword: "systems go"}, true, ""},
		{"keyword missing", Check{Kind: KindKeyword, Target: srv.URL + "/ok", Keyword: "outage"}, false, "does not contain"},
		{"timeout", Check{Kind: KindHTTP, Target: srv.URL + "/slow", Timeout: 1}, false, "no answer within 1s"},
		{"tcp", Check{Kind: KindTCP, Target: host}, true, ""},
		{"bad kind", Check{Kind: "ping", Target: host}, false, "unknown"},
	} {
		res := c.Run(ctx, tc.check)
		if res.OK != tc.ok || !strings.Contains(res.Error, tc.err) {
			t.Errorf("%s: %+v", tc.name, res)
		}
		if tc.check.Kind != KindTCP && tc.name == "ok" && (res.CertExpires.IsZero() || res.StatusCode != 200) {
			t.Errorf("%s: no certificate expiry or status: %+v", tc.name, res)
		}
	}
	// Without a trusted certificate, the check fails.
	if res := (&Checker{AllowPrivate: true}).Run(ctx, Check{Kind: KindHTTP, Target: srv.URL + "/ok"}); res.OK || !strings.Contains(res.Error, "certificate") {
		t.Errorf("untrusted certificate: %+v", res)
	}
	// Checks run from outside: private addresses are refused, after DNS
	// too.
	public := &Checker{Roots: roots}
	for _, target := range []string{srv.URL + "/ok", "https://localhost:" + srv.URL[strings.LastIndex(srv.URL, ":")+1:] + "/ok"} {
		if res := public.Run(ctx, Check{Kind: KindHTTP, Target: target}); res.OK || !strings.Contains(res.Error, "public internet") {
			t.Errorf("private %s: %+v", target, res)
		}
	}
	if res := public.Run(ctx, Check{Kind: KindTCP, Target: host}); res.OK || !strings.Contains(res.Error, "public internet") {
		t.Errorf("private tcp: %+v", res)
	}
}

func TestPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "203.0.113.9": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "192.168.1.1": false, "172.16.0.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "100.127.255.254": false, "0.0.0.0": false, "::1": false, "fd00::1": false, "fe80::1": false,
		"::ffff:127.0.0.1": false, "224.0.0.1": false,
	} {
		if got := Public(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Public(%s) = %v", addr, got)
		}
	}
}

func TestRunner(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	var mu sync.Mutex
	var got []Result
	calls := 0
	done := make(chan struct{})
	r := &Runner{
		Checker:  &Checker{AllowPrivate: true},
		Every:    200 * time.Millisecond,
		noSpread: true,
		Exchange: func(_ context.Context, results []Result) ([]Check, error) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			got = append(got, results...)
			if len(got) > 0 {
				select {
				case <-done:
				default:
					close(done)
				}
			}
			return []Check{{ID: 7, Kind: KindTCP, Target: ln.Addr().String(), Interval: 30, Timeout: 2}}, nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go r.Run(ctx)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("no result reached slipd")
	}
	cancel()
	mu.Lock()
	defer mu.Unlock()
	if got[0].CheckID != 7 || !got[0].OK || calls < 2 {
		t.Fatalf("results %+v after %d exchanges", got, calls)
	}
}
