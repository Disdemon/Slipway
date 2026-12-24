package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

func TestCloudServers(t *testing.T) {
	s := openStore(t)
	if _, err := s.CloudToken(ctx, "hetzner"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no token: %v", err)
	}
	if err := s.SaveCloudToken(ctx, "hetzner", "htok-secret", t0); err != nil {
		t.Fatal(err)
	}
	var raw string
	_ = s.pool.QueryRow(ctx, "SELECT token FROM cloud_tokens").Scan(&raw)
	if strings.Contains(raw, "htok-secret") {
		t.Fatal("the token is stored in the clear")
	}
	if tok, err := s.CloudToken(ctx, "hetzner"); err != nil || tok != "htok-secret" {
		t.Fatalf("token %q %v", tok, err)
	}
	if list, _ := s.CloudTokens(ctx); len(list) != 1 || list[0].Provider != "hetzner" {
		t.Fatalf("tokens %+v", list)
	}

	c := CloudServer{ID: "cs1", Provider: "hetzner", ProviderID: "42", Name: "web-1", Region: "fsn1", Size: "cx22", Image: "ubuntu-24.04",
		Monthly: 4.51, Currency: "EUR", Status: CloudBooting, JoinTokenID: "tok-web", CreatedAt: t0}
	if err := s.AddCloudServer(ctx, c); err != nil {
		t.Fatal(err)
	}
	dup := c
	dup.ID = "cs2"
	if err := s.AddCloudServer(ctx, dup); !errors.Is(err, ErrConflict) {
		t.Fatalf("same name: %v", err)
	}
	c.IPv4, c.IPv6 = "203.0.113.10", "2001:db8::1"
	if err := s.UpdateCloudServer(ctx, c, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Joining with its token links it.
	addToken(t, s, "tok-web", "secret", 1)
	if _, err := s.EnrollNode(ctx, "tok-web", "secret", t0, Node{ID: "n-web", EnrolledAt: t0}); err != nil {
		t.Fatal(err)
	}
	got, err := s.CloudServer(ctx, "n-web")
	if err != nil || got.ID != "cs1" || got.Status != CloudReady || got.NodeID != "n-web" || got.IPv4 != "203.0.113.10" {
		t.Fatalf("linked %+v %v", got, err)
	}
	// A node that joined by hand is no cloud server.
	enroll(t, s, "n-hand", t0)
	if _, err := s.CloudServer(ctx, "n-hand"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hand node: %v", err)
	}
	// Addresses: the cloud server's, else the mesh endpoint's public IP.
	if _, err := s.SetNodeMesh(ctx, "n-hand", "key", "198.51.100.7:51820", 64); err != nil {
		t.Fatal(err)
	}
	enroll(t, s, "n-private", t0)
	if _, err := s.SetNodeMesh(ctx, "n-private", "key2", "10.0.0.5:51820", 64); err != nil {
		t.Fatal(err)
	}
	addrs, err := s.NodeAddresses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if addrs["n-web"] != (NodeAddress{IPv4: "203.0.113.10", IPv6: "2001:db8::1"}) || addrs["n-hand"].IPv4 != "198.51.100.7" ||
		addrs["n-private"] != (NodeAddress{}) {
		t.Fatalf("addresses %+v", addrs)
	}
	if list, _ := s.CloudServers(ctx); len(list) != 1 {
		t.Fatalf("servers %+v", list)
	}
	if err := s.DeleteCloudServer(ctx, "cs1"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCloudToken(ctx, "hetzner"); err != nil {
		t.Fatal(err)
	}
}

func TestDNSAndPublicHosts(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		ServiceOptions{Domains: []Domain{{Host: "shop.example.com", Proxied: true}, {Host: "www.example.com"}}}, t0); err != nil {
		t.Fatal(err)
	}
	svc, err := s.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(svc.Domains) != 2 || !svc.Domains[0].Proxied || svc.Domains[1].Proxied || svc.Domains[1].Port != DefaultDomainPort {
		t.Fatalf("domains %+v", svc.Domains)
	}
	hosts, err := s.PublicHosts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 || hosts[0].Host != "shop.example.com" || !hosts[0].Proxied || !slices.Equal(hosts[0].NodeIDs, []string{"n1"}) ||
		hosts[0].Project != "shop" || hosts[0].Service != "web" {
		t.Fatalf("hosts %+v", hosts)
	}

	yes := true
	if ch, err := s.SetDomainCloudflare(ctx, "shop", "WWW.example.com", CloudflareChange{Proxied: &yes}); err != nil || len(ch.Nodes) == 0 {
		t.Fatal(err)
	}
	if _, err := s.SetDomainCloudflare(ctx, "other", "www.example.com", CloudflareChange{Proxied: &yes}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other project: %v", err)
	}
	if hosts, _ = s.PublicHosts(ctx); !hosts[1].Proxied {
		t.Fatalf("proxied %+v", hosts[1])
	}
	if _, _, err := s.DNSToken(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no token: %v", err)
	}
	if err := s.SaveDNSToken(ctx, "cf-secret", t0); err != nil {
		t.Fatal(err)
	}
	if tok, at, err := s.DNSToken(ctx); err != nil || tok != "cf-secret" || !at.Equal(t0) {
		t.Fatalf("token %q %v %v", tok, at, err)
	}
	r := DNSRecord{Host: "shop.example.com", Type: "A", Content: "203.0.113.1", ZoneID: "z1", RecordID: "r1", CreatedAt: t0}
	if err := s.SaveDNSRecord(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.RecordID, r.Proxied = "r2", true
	if err := s.SaveDNSRecord(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.DNSRecords(ctx); len(list) != 1 || list[0].RecordID != "r2" || !list[0].Proxied {
		t.Fatalf("records %+v", list)
	}
	if err := s.DeleteDNSRecord(ctx, r); err != nil {
		t.Fatal(err)
	}
	_ = s.SaveDNSRecord(ctx, r)
	if err := s.DeleteDNSToken(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.DNSRecords(ctx); len(list) != 0 {
		t.Fatalf("records kept without a token: %+v", list)
	}
}

func TestWildcardCerts(t *testing.T) {
	s := openStore(t)
	if err := s.AddWildcardCert(ctx, "*.preview.example.com", true, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWildcardCert(ctx, "*.apps.example.com", false, t0); err != nil {
		t.Fatal(err)
	}
	// Adding an automatic one by hand makes it the person's.
	if err := s.AddWildcardCert(ctx, "*.preview.example.com", false, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.FailWildcardCert(ctx, "*.apps.example.com", "zone not found", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	exp := t0.Add(90 * 24 * time.Hour)
	if err := s.SaveWildcardCert(ctx, "*.preview.example.com", "CERT", "KEY-secret", exp, t0); err != nil {
		t.Fatal(err)
	}
	var raw string
	_ = s.pool.QueryRow(ctx, "SELECT key_pem FROM wildcard_certs WHERE name = '*.preview.example.com'").Scan(&raw)
	if strings.Contains(raw, "KEY-secret") {
		t.Fatal("the key is stored in the clear")
	}
	list, err := s.WildcardCerts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "*.apps.example.com" || list[0].Status != "failed" || list[0].NextTry == nil ||
		list[1].Status != "issued" || list[1].Auto || list[1].KeyPEM != "KEY-secret" || !list[1].NotAfter.Equal(exp) {
		t.Fatalf("certs %+v", list)
	}
	// A renewal that fails keeps the issued certificate in use.
	_ = s.FailWildcardCert(ctx, "*.preview.example.com", "rate limited", t0.Add(time.Hour))
	if list, _ = s.WildcardCerts(ctx); list[1].Status != "issued" || list[1].Message != "rate limited" {
		t.Fatalf("failed renewal %+v", list[1])
	}
	if err := s.RetryWildcardCert(ctx, "*.apps.example.com"); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.WildcardCerts(ctx); list[0].NextTry != nil {
		t.Fatalf("retry %+v", list[0])
	}
	if err := s.DeleteWildcardCert(ctx, "*.apps.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteWildcardCert(ctx, "*.apps.example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete again: %v", err)
	}

	calls := 0
	newKey := func() ([]byte, error) { calls++; return []byte("ACME-KEY"), nil }
	k1, err := s.ACMEAccountKey(ctx, newKey, t0)
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := s.ACMEAccountKey(ctx, newKey, t0)
	if k1 != "ACME-KEY" || k2 != k1 || calls != 1 {
		t.Fatalf("account key %q %q %d", k1, k2, calls)
	}

	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE projects SET preview_settings = '{"domain":"Preview.Example.com"}' WHERE name = 'shop'`); err != nil {
		t.Fatal(err)
	}
	if d, err := s.PreviewDomains(ctx); err != nil || !slices.Equal(d, []string{"preview.example.com"}) {
		t.Fatalf("preview domains %v %v", d, err)
	}
}

func TestTunnels(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	tun := Tunnel{NodeID: "n1", AccountID: "a1", TunnelID: "t1", Name: "slipway-n1", Token: "tunnel-secret", CreatedAt: t0}
	if err := s.AddTunnel(ctx, tun); err != nil {
		t.Fatal(err)
	}
	other := tun
	other.TunnelID = "t2"
	if err := s.AddTunnel(ctx, other); !errors.Is(err, ErrConflict) {
		t.Errorf("a second one of a server: %v", err)
	}
	var raw string
	if err := s.pool.QueryRow(ctx, "SELECT token FROM tunnels").Scan(&raw); err != nil || strings.Contains(raw, "secret") {
		t.Errorf("the token is stored as %q, %v", raw, err)
	}
	if list, err := s.Tunnels(ctx); err != nil || len(list) != 1 || list[0].Token != tun.Token || list[0].Removing || list[0].Target() != "t1.cfargotunnel.com" {
		t.Errorf("tunnels %+v, %v", list, err)
	}
	if err := s.RemoveTunnel(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveTunnel(ctx, "n2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a server without: %v", err)
	}
	if list, _ := s.Tunnels(ctx); len(list) != 1 || !list[0].Removing {
		t.Errorf("turned off: %+v", list)
	}
	if err := s.DeleteTunnel(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.Tunnels(ctx); len(list) != 0 {
		t.Errorf("deleted: %+v", list)
	}
	if err := s.SetNodeDashboard(ctx, "n1", "slip.example.com"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Dashboards(ctx); err != nil || len(d) != 1 || d["n1"] != "slip.example.com" {
		t.Errorf("dashboards %v, %v", d, err)
	}
}

func TestWhatCloudflareStores(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put := func(domains ...Domain) {
		t.Helper()
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, ServiceOptions{Domains: domains}, t0); err != nil {
			t.Fatal(err)
		}
	}
	put(Domain{Host: "a.example.com", Proxied: true}, Domain{Host: "b.example.com"}, Domain{Host: "c.example.com"})
	// Not proxied, but behind a tunnel, whose record always is.
	if err := s.ReplaceDNSRecords(ctx, "c.example.com", []DNSRecord{{Host: "c.example.com", Type: "CNAME", Content: "t1.cfargotunnel.com", ZoneID: "z1", RecordID: "r1", Proxied: true, CreatedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	list := func() []CachedHost {
		t.Helper()
		l, err := s.CachedHosts(ctx)
		if err != nil || len(l) != 2 || l[0].Host != "a.example.com" || l[1].Host != "c.example.com" || l[0].Project != "shop" {
			t.Fatalf("cached %+v, %v", l, err)
		}
		return l
	}
	first := list()
	again := t0.Add(time.Minute)
	if err := s.CacheCleared(ctx, first, t0, &again); err != nil {
		t.Fatal(err)
	}
	if l := list(); l[0].Cleared != l[0].Version || !l[0].ClearedAt.Equal(t0) || !l[0].AgainAt.Equal(again) {
		t.Errorf("cleared: %+v", l[0])
	}
	// Rules answer for the app, so a change of them counts.
	if _, _, err := s.SetDomainRules(ctx, "shop", "a.example.com", EdgeRules{Headers: []HeaderRule{{Action: "set", Name: "X-A", Value: "b"}}}, t0); err != nil {
		t.Fatal(err)
	}
	if l := list(); l[0].Version == l[0].Cleared || l[1].Version != l[1].Cleared {
		t.Errorf("after new rules: %+v", l)
	}
	yes := true
	if _, err := s.SetDomainCloudflare(ctx, "shop", "a.example.com", CloudflareChange{NoCache: &yes}); err != nil {
		t.Fatal(err)
	}
	if l := list(); l[0].Version != "off" {
		t.Errorf("storing nothing: %+v", l[0])
	}
	svc, err := s.GetService(ctx, "shop", "", "web")
	if err != nil || !svc.Domains[0].Proxied || !svc.Domains[0].NoCache {
		t.Errorf("domains %+v, %v", svc.Domains, err)
	}
}
