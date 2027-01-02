package mesh

import "testing"

func TestPlan(t *testing.T) {
	p := MustPlan(DefaultCIDR)
	if p.MaxNodes() != 256 || Slots != 64 {
		t.Fatalf("max nodes %d, slots %d", p.MaxNodes(), Slots)
	}
	for _, c := range []struct{ got, want string }{
		{p.NodeCIDR(0), "10.240.0.0/20"},
		{p.NodeCIDR(1), "10.240.16.0/20"},
		{p.NodeCIDR(255), "10.255.240.0/20"},
		{p.NodeAddress(1), "10.240.16.1"},
		{p.Subnet(1, 1), "10.240.16.64/26"},
		{p.Subnet(1, 63), "10.240.31.192/26"},
		{Bridge(7), "dkf7"},
		{NetworkName("shop", "production"), "dokforge-shop"},
		{NetworkName("shop", "staging"), "dokforge-shop.staging"},
	} {
		if c.got != c.want {
			t.Errorf("got %s, want %s", c.got, c.want)
		}
	}
	for _, bad := range []string{"10.0.0.0/24", "fd00::/48", "nope"} {
		if _, err := NewPlan(bad); err == nil {
			t.Errorf("NewPlan(%q) accepted", bad)
		}
	}
	if q := MustPlan("10.1.2.3/16"); q.CIDR() != "10.1.0.0/16" || q.MaxNodes() != 16 {
		t.Fatalf("%s %d", q.CIDR(), q.MaxNodes())
	}
}

func TestProxyAddress(t *testing.T) {
	for subnet, want := range map[string]string{
		"10.240.16.64/26":  "10.240.16.126",
		"10.240.31.192/26": "10.240.31.254",
		"10.0.0.0/24":      "10.0.0.254",
	} {
		if got, err := ProxyAddress(subnet); err != nil || got != want {
			t.Errorf("ProxyAddress(%s) = %s, %v; want %s", subnet, got, err, want)
		}
	}
	for _, bad := range []string{"nope", "fd00::/64", "10.0.0.1/32"} {
		if _, err := ProxyAddress(bad); err == nil {
			t.Errorf("ProxyAddress(%q) accepted", bad)
		}
	}
}
