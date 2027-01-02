package mesh

import (
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

func query(t *testing.T, name string, typ dnsmessage.Type) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 77, RecursionDesired: true})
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

func parse(t *testing.T, resp []byte) (dnsmessage.Header, []dnsmessage.Resource) {
	t.Helper()
	var m dnsmessage.Message
	if err := m.Unpack(resp); err != nil {
		t.Fatal(err)
	}
	return m.Header, m.Answers
}

func testDNS() *DNS {
	d := &DNS{Log: slog.New(slog.DiscardHandler)}
	d.Update(&agentv1.Mesh{Networks: []*agentv1.MeshNetwork{
		{Subnet: "10.240.0.64/26", Domain: "shop.internal", Records: []*agentv1.MeshRecord{{Name: "db", Address: "10.240.16.66"}, {Name: "files", Address: "10.240.16.67"}, {Name: "*.files", Address: "10.240.16.67"}}},
		{Subnet: "10.240.0.128/26", Domain: "staging.shop.internal", Records: []*agentv1.MeshRecord{{Name: "db", Address: "10.240.16.130"}}},
	}})
	return d
}

func TestDNSAnswers(t *testing.T) {
	d := testDNS()
	shop, staging, stranger := netip.MustParseAddr("10.240.0.70"), netip.MustParseAddr("10.240.0.130"), netip.MustParseAddr("172.17.0.2")
	for _, c := range []struct {
		name    string
		typ     dnsmessage.Type
		from    netip.Addr
		rcode   dnsmessage.RCode
		answer  string
		forward bool
	}{
		{"db.shop.internal.", dnsmessage.TypeA, shop, dnsmessage.RCodeSuccess, "10.240.16.66", false},
		{"DB.Shop.Internal.", dnsmessage.TypeA, shop, dnsmessage.RCodeSuccess, "10.240.16.66", false},
		{"db.staging.shop.internal.", dnsmessage.TypeA, staging, dnsmessage.RCodeSuccess, "10.240.16.130", false},
		{"db.shop.internal.", dnsmessage.TypeAAAA, shop, dnsmessage.RCodeSuccess, "", false},
		// Another environment's names do not exist for a container.
		{"db.staging.shop.internal.", dnsmessage.TypeA, shop, dnsmessage.RCodeNameError, "", false},
		{"db.shop.internal.", dnsmessage.TypeA, staging, dnsmessage.RCodeNameError, "", false},
		{"cache.shop.internal.", dnsmessage.TypeA, shop, dnsmessage.RCodeNameError, "", false},
		{"x.db.shop.internal.", dnsmessage.TypeA, shop, dnsmessage.RCodeNameError, "", false},
		// A bucket of file storage.
		{"photos.files.shop.internal.", dnsmessage.TypeA, shop, dnsmessage.RCodeSuccess, "10.240.16.67", false},
		{"x.photos.files.shop.internal.", dnsmessage.TypeA, shop, dnsmessage.RCodeNameError, "", false},
		{"photos.files.shop.internal.", dnsmessage.TypeA, staging, dnsmessage.RCodeNameError, "", false},
		{"db.shop.internal.", dnsmessage.TypeA, stranger, dnsmessage.RCodeRefused, "", false},
		// A bare name, as musl sends it with Docker's ndots:0.
		{"db.", dnsmessage.TypeA, shop, dnsmessage.RCodeSuccess, "10.240.16.66", false},
		{"db.", dnsmessage.TypeA, staging, dnsmessage.RCodeSuccess, "10.240.16.130", false},
		{"cache.", dnsmessage.TypeA, shop, 0, "", true},
		{"example.com.", dnsmessage.TypeA, shop, 0, "", true},
	} {
		resp, forward := d.answer(query(t, c.name, c.typ), c.from)
		if forward != c.forward {
			t.Errorf("%s from %s: forward %v", c.name, c.from, forward)
			continue
		}
		if forward {
			continue
		}
		h, answers := parse(t, resp)
		if h.ID != 77 || !h.Response || h.RCode != c.rcode {
			t.Errorf("%s from %s: header %+v", c.name, c.from, h)
		}
		var got string
		if len(answers) == 1 {
			a := answers[0].Body.(*dnsmessage.AResource).A
			got = netip.AddrFrom4(a).String()
		}
		if got != c.answer {
			t.Errorf("%s from %s: answer %q, want %q", c.name, c.from, got, c.answer)
		}
	}
}

func TestDNSAnswersEveryReplica(t *testing.T) {
	d := &DNS{Log: slog.New(slog.DiscardHandler)}
	d.Update(&agentv1.Mesh{Networks: []*agentv1.MeshNetwork{{Subnet: "10.240.0.64/26", Domain: "shop.internal", Records: []*agentv1.MeshRecord{
		{Name: "web", Address: "10.240.16.66"}, {Name: "web", Address: "10.240.32.66"}, {Name: "web", Address: "10.240.16.66"},
	}}}})
	resp, _ := d.answer(query(t, "web.shop.internal.", dnsmessage.TypeA), netip.MustParseAddr("10.240.0.70"))
	_, answers := parse(t, resp)
	var got []string
	for _, a := range answers {
		got = append(got, netip.AddrFrom4(a.Body.(*dnsmessage.AResource).A).String())
	}
	if !slices.Equal(got, []string{"10.240.16.66", "10.240.32.66"}) {
		t.Fatalf("answers %v", got)
	}
}

func TestDNSForwards(t *testing.T) {
	// A stand-in upstream that answers everything with 192.0.2.1.
	up, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := up.ReadFrom(buf)
			if err != nil {
				return
			}
			a := netip.MustParseAddr("192.0.2.1")
			_, _ = up.WriteTo(reply(buf[:n], dnsmessage.RCodeSuccess, []netip.Addr{a}), from)
		}
	}()
	d := testDNS()
	d.Upstream = []string{up.LocalAddr().String()}
	h, answers := parse(t, d.Handle(query(t, "example.com.", dnsmessage.TypeA), netip.MustParseAddr("10.240.0.70"), "udp"))
	if h.RCode != dnsmessage.RCodeSuccess || len(answers) != 1 {
		t.Fatalf("forwarded: %+v %v", h, answers)
	}
	d.Upstream = []string{}
	if h, _ := parse(t, d.Handle(query(t, "example.com.", dnsmessage.TypeA), netip.MustParseAddr("10.240.0.70"), "udp")); h.RCode != dnsmessage.RCodeServerFailure {
		t.Fatalf("without upstream: %+v", h)
	}
}

func TestResolvConf(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte("# stub\nnameserver 127.0.0.53\nnameserver ::1\noptions edns0\nsearch example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolvConf(path); !slices.Equal(got, []string{"127.0.0.53:53", "[::1]:53"}) {
		t.Fatalf("%q", got)
	}
}

func TestRules(t *testing.T) {
	m := &agentv1.Mesh{Cidr: "10.240.0.0/12", NodeCidr: "10.240.0.0/20", NodeAddress: "10.240.0.1", ListenPort: 51820,
		Networks: []*agentv1.MeshNetwork{{Bridge: "dkf1", Subnet: "10.240.0.64/26", PeerSubnets: []string{"10.240.16.64/26"}}}}
	rules := Rules(m, false)
	for _, want := range []string{
		"-A DOKFORGE-FWD -i dkf-mesh -s 10.240.16.64/26 -d 10.240.0.64/26 -j ACCEPT\n",
		"-A DOKFORGE-FWD -i dkf1 -o dkf-mesh -s 10.240.0.64/26 -d 10.240.16.64/26 -j ACCEPT\n",
		"-A DOKFORGE-FWD -i dkf1 -d 10.240.0.0/20 ! -o dkf1 -j DROP\n",
		"-A DOKFORGE-FWD -i dkf-mesh -j DROP\n",
		"-A DOKFORGE-IN -p udp --dport 51820 -j ACCEPT\n",
		"-A DOKFORGE-IN -i dkf-mesh -d 10.240.0.1 -p tcp --dport 5443 -j ACCEPT\n",
		"-A DOKFORGE-IN -s 10.240.0.0/20 -d 10.240.0.1 -p udp --dport 53 -j ACCEPT\n",
		"-A DOKFORGE-NAT -s 10.240.0.0/20 -d 10.240.0.0/12 -j RETURN\n",
		"-A DOKFORGE-NAT -s 10.240.0.0/20 ! -o dkf+ -j MASQUERADE\n",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("rules lack %q", want)
		}
	}
	// The server's own connections over the mesh get their replies.
	replies := strings.Index(rules, "-A DOKFORGE-IN -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT\n")
	if drop := strings.Index(rules, "-A DOKFORGE-IN -i dkf-mesh -j DROP\n"); replies < 0 || replies > drop {
		t.Errorf("replies over the mesh are not accepted before the drop:\n%s", rules)
	}
	// Other servers pull from the registry, and do not write to it.
	if strings.Contains(rules, "5445") {
		t.Errorf("the registry's writable side is open to other servers:\n%s", rules)
	}
	if n := strings.Count(rules, "\nCOMMIT\n"); n != 3 {
		t.Fatalf("%d tables:\n%s", n, rules)
	}
}

func TestRulesCloudMetadata(t *testing.T) {
	m := &agentv1.Mesh{Cidr: "10.240.0.0/12", NodeCidr: "10.240.0.0/20", NodeAddress: "10.240.0.1", ListenPort: 51820}
	rules := Rules(m, false)
	first := strings.Index(rules, "-A DOKFORGE-FWD -d 10.240.0.0/20 -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT\n")
	for _, want := range []string{
		"-A DOKFORGE-FWD -s 10.240.0.0/20 -d 169.254.0.0/16 -p tcp ! --dport 53 -j REJECT --reject-with tcp-reset\n",
		"-A DOKFORGE-FWD -i docker0 -d 169.254.0.0/16 -p tcp ! --dport 53 -j REJECT --reject-with tcp-reset\n",
		"-A DOKFORGE-FWD -s 10.240.0.0/20 -d 100.100.100.200/32 -p tcp ! --dport 53 -j REJECT --reject-with tcp-reset\n",
		"-A DOKFORGE-FWD -i docker0 -d 168.63.129.16/32 -p tcp ! --dport 53 -j REJECT --reject-with tcp-reset\n",
	} {
		if i := strings.Index(rules, want); i < 0 || i > first {
			t.Errorf("%q is not before the rules that accept:\n%s", want, rules)
		}
	}
	if rules := Rules(m, true); strings.Contains(rules, "169.254") || strings.Contains(rules, "REJECT") {
		t.Errorf("metadata is allowed, and still refused:\n%s", rules)
	}
}

func TestRulesPublicPorts(t *testing.T) {
	m := &agentv1.Mesh{Cidr: "10.240.0.0/12", NodeCidr: "10.240.0.0/20", NodeAddress: "10.240.0.1", ListenPort: 51820,
		PublicPorts: []*agentv1.PublicPort{{Port: 20001, Allow: []string{"203.0.113.7/32", "198.51.100.0/24"}}}}
	rules := Rules(m, false)
	match := "-d 10.240.0.0/20 -p tcp -m conntrack --ctstate DNAT --ctorigdstport 20001"
	allow := strings.Index(rules, "-A DOKFORGE-FWD -s 203.0.113.7/32 "+match+" -j RETURN\n")
	allow2 := strings.Index(rules, "-A DOKFORGE-FWD -s 198.51.100.0/24 "+match+" -j RETURN\n")
	drop := strings.Index(rules, "-A DOKFORGE-FWD "+match+" -j DROP\n")
	docker := strings.Index(rules, "-A DOKFORGE-FWD -d 10.240.0.0/20 -m conntrack --ctstate DNAT -j RETURN\n")
	if allow < 0 || allow2 < 0 || drop < 0 || docker < 0 || !(allow < drop && allow2 < drop && drop < docker) {
		t.Fatalf("the allowlist does not come before Docker's published ports:\n%s", rules)
	}
}
