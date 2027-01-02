package proxy

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func query(t *testing.T, name string, typ dnsmessage.Type) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 4242, RecursionDesired: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET}); err != nil {
		t.Fatal(err)
	}
	out, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func parse(t *testing.T, resp []byte) (dnsmessage.Header, []netip.Addr) {
	t.Helper()
	var p dnsmessage.Parser
	h, err := p.Start(resp)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SkipAllQuestions(); err != nil {
		t.Fatal(err)
	}
	var out []netip.Addr
	for {
		rh, err := p.AnswerHeader()
		if err != nil {
			break
		}
		a, err := p.AResource()
		if err != nil {
			t.Fatal(err)
		}
		if rh.Type == dnsmessage.TypeA {
			out = append(out, netip.AddrFrom4(a.A))
		}
	}
	return h, out
}

func TestResolverAnswers(t *testing.T) {
	r := &Resolver{}
	r.Set(map[string][]netip.Addr{
		LookupName("shop-web"): {netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("10.0.0.6")},
		LookupName("idle"):     {},
	})
	for _, tc := range []struct {
		name  string
		typ   dnsmessage.Type
		rcode dnsmessage.RCode
		addrs int
	}{
		{"shop-web.upstreams.dokforge.", dnsmessage.TypeA, dnsmessage.RCodeSuccess, 2},
		{"SHOP-WEB.Upstreams.DokForge.", dnsmessage.TypeA, dnsmessage.RCodeSuccess, 2},
		{"shop-web.upstreams.dokforge.", dnsmessage.TypeAAAA, dnsmessage.RCodeSuccess, 0},
		{"idle.upstreams.dokforge.", dnsmessage.TypeA, dnsmessage.RCodeSuccess, 0},
		{"gone.upstreams.dokforge.", dnsmessage.TypeA, dnsmessage.RCodeNameError, 0},
		{"example.com.", dnsmessage.TypeA, dnsmessage.RCodeNameError, 0},
	} {
		h, got := parse(t, r.Answer(query(t, tc.name, tc.typ)))
		if h.ID != 4242 || !h.Response || !h.Authoritative || h.RCode != tc.rcode || len(got) != tc.addrs {
			t.Errorf("%s %v: header %+v, answers %v", tc.name, tc.typ, h, got)
		}
	}
}

func TestLookupName(t *testing.T) {
	if got := LookupName("Shop-Web-r2"); got != "shop-web-r2.upstreams.dokforge." {
		t.Errorf("LookupName = %q", got)
	}
	long := LookupName(strings.Repeat("x", 70))
	if label, _, _ := strings.Cut(long, "."); len(label) > 63 || !validLabel(label) {
		t.Errorf("LookupName(long) = %q", long)
	}
	if LookupName("a_b") == LookupName("a.b") || !strings.HasSuffix(LookupName("a_b"), LookupSuffix) {
		t.Error("invalid labels must hash to distinct valid names")
	}
}

// Caddy looks the names up with Go's resolver dialing the Unix socket,
// which it then treats as a datagram connection. Other resolvers frame
// queries as over TCP.
func TestResolverOverUnixSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Go's own resolver does not run on Windows")
	}
	dir, err := os.MkdirTemp("", "dns")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "dns.sock")
	if err := os.WriteFile(path, nil, 0o600); err != nil { // as an earlier agent left it
		t.Fatal(err)
	}
	r := &Resolver{}
	if err := r.Listen(path); err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Listen(path); err != nil {
		t.Fatalf("listening again: %v", err)
	}
	r.Set(map[string][]netip.Addr{LookupName("web"): {netip.MustParseAddr("172.18.0.9")}})

	res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ips, err := res.LookupIP(ctx, "ip4", "web.upstreams.dokforge.")
	if err != nil || len(ips) != 1 || ips[0].String() != "172.18.0.9" {
		t.Fatalf("LookupIP = %v, %v", ips, err)
	}
	// The name moves to another container.
	r.Set(map[string][]netip.Addr{LookupName("web"): {netip.MustParseAddr("172.18.0.10"), netip.MustParseAddr("172.18.0.11")}})
	ips, err = res.LookupIP(ctx, "ip4", "web.upstreams.dokforge.")
	got := []string{}
	for _, ip := range ips {
		got = append(got, ip.String())
	}
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []string{"172.18.0.10", "172.18.0.11"}) {
		t.Fatalf("LookupIP after the switch = %v, %v", got, err)
	}
	if _, err := res.LookupIP(ctx, "ip4", "gone.upstreams.dokforge."); err == nil {
		t.Fatal("an unknown name resolved")
	}

	// Length-prefixed, as over TCP.
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	q := query(t, "web.upstreams.dokforge.", dnsmessage.TypeA)
	if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(buf)
	if err != nil || n < 2 || int(binary.BigEndian.Uint16(buf)) != n-2 {
		t.Fatalf("stream answer: %d bytes, %v", n, err)
	}
	if _, a := parse(t, buf[2:n]); len(a) != 2 {
		t.Fatalf("stream answer has %v", a)
	}
}
