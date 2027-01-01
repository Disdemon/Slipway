package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/peer"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/cloudflare"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// cloudflareExtras is the rest of the stand-in for Cloudflare: tunnels, the
// cache and changes of several records.
type cloudflareExtras struct {
	accounts int                          // of the zones; 0 is one
	tunnels  map[string]map[string]string // by ID: name, status, busy
	purged   [][]string
	deny     string // the part of the API the token may not use
	batches  int
	down     bool // answers nothing about tunnels
}

func (f *fakeClouds) zoneList() []any {
	out := []any{map[string]any{"id": "z1", "name": "example.com", "account": map[string]any{"id": "a1", "name": "Ada"}}}
	if f.accounts > 1 {
		out = append(out, map[string]any{"id": "z2", "name": "other.org", "account": map[string]any{"id": "a2", "name": "Bob"}})
	}
	return out
}

// add makes a record, unless a CNAME would have to share its name.
func (f *fakeClouds) add(rec map[string]any) string {
	for _, r := range f.records {
		if r["name"] == rec["name"] && (r["type"] == "CNAME" || rec["type"] == "CNAME") {
			return "An A, AAAA, or CNAME record with that host already exists."
		}
	}
	f.nextID++
	rec["id"] = fmt.Sprint("r", f.nextID)
	f.records[rec["id"].(string)] = rec
	return ""
}

func (f *fakeClouds) serveExtras(w http.ResponseWriter, r *http.Request, path string, ok func(any)) {
	refuse := func(code int, msg string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": 1, "message": msg}}})
	}
	if f.deny != "" && strings.Contains(path, f.deny) {
		refuse(http.StatusForbidden, "Authentication error")
		return
	}
	id := strings.TrimPrefix(path, "/accounts/a1/cfd_tunnel/")
	switch {
	case path == "/zones/z1/purge_cache":
		var req struct{ Hosts []string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.purged = append(f.purged, req.Hosts)
		ok(map[string]any{"id": "z1"})
	case path == "/zones/z1/dns_records/batch":
		var req struct {
			Deletes []struct{ ID string }
			Posts   []map[string]any
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.batches++
		before := maps.Clone(f.records)
		for _, d := range req.Deletes {
			if f.records[d.ID] == nil {
				f.records = before
				refuse(http.StatusNotFound, "Record does not exist.")
				return
			}
			delete(f.records, d.ID)
		}
		for _, p := range req.Posts {
			if msg := f.add(p); msg != "" {
				f.records = before
				refuse(http.StatusBadRequest, msg)
				return
			}
		}
		ok(map[string]any{"posts": req.Posts})
	case path == "/accounts/a1/cfd_tunnel" && r.Method == http.MethodPost:
		var req struct {
			Name      string `json:"name"`
			ConfigSrc string `json:"config_src"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.ConfigSrc != "local" {
			refuse(http.StatusBadRequest, "configured at Cloudflare")
			return
		}
		if f.tunnels == nil {
			f.tunnels = map[string]map[string]string{}
		}
		tid := fmt.Sprintf("tunnel-%d", len(f.tunnels)+1)
		f.tunnels[tid] = map[string]string{"name": req.Name, "status": "inactive"}
		ok(map[string]any{"id": tid, "name": req.Name, "status": "inactive"})
	case f.down:
		refuse(http.StatusBadGateway, "Bad gateway")
	case strings.HasSuffix(path, "/cfd_tunnel") && r.Method == http.MethodGet:
		ok([]any{})
	case r.Method == http.MethodGet && strings.HasSuffix(id, "/token"):
		ok("token-of-" + strings.TrimSuffix(id, "/token"))
	case r.Method == http.MethodDelete && strings.HasSuffix(id, "/connections"):
		ok(nil)
	case f.tunnels[id] == nil:
		refuse(http.StatusNotFound, "Tunnel not found")
	case r.Method == http.MethodDelete:
		if f.tunnels[id]["busy"] != "" {
			refuse(http.StatusBadRequest, "the tunnel has active connections")
			return
		}
		delete(f.tunnels, id)
		ok(nil)
	default:
		ok(map[string]any{"id": id, "name": f.tunnels[id]["name"], "status": f.tunnels[id]["status"]})
	}
}

func (f *fakeClouds) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// contents are the records of a name, as "CNAME x" or "A 1.2.3.4".
func (f *fakeClouds) contents(name string) string {
	var out []string
	for _, r := range f.recordsFor(name) {
		s := fmt.Sprint(r["type"], " ", r["content"])
		if r["proxied"] == true {
			s += " proxied"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

type cloudflareHarness struct {
	*ControlPlane
	f   *fakeClouds
	now time.Time
	t   *testing.T
}

func newCloudflare(t *testing.T, nodes ...string) *cloudflareHarness {
	f, srv := newFakeClouds(t)
	h := &cloudflareHarness{f: f, now: time.Now().Truncate(time.Second), t: t}
	h.ControlPlane = provisioningCP(t, srv, func() time.Time { return h.now })
	for i, n := range nodes {
		enrollTestNode(t, h.ControlPlane, n)
		if _, err := h.store.SetNodeMesh(t.Context(), n, "key-"+n, fmt.Sprintf("203.0.113.%d:51820", i+1), 64); err != nil {
			t.Fatal(err)
		}
		sub := h.hub.subscribe(n, h.now, true, true, true, true, true, true, true, true, true, true)
		h.hub.runsTunnel(n, true)
		t.Cleanup(func() { h.hub.unsubscribe(sub, h.now) })
	}
	if _, err := h.store.CreateProject(t.Context(), "shop", h.now); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *cloudflareHarness) put(name, node string, domains ...state.Domain) state.Service {
	h.t.Helper()
	svc, _, err := h.store.PutService(h.t.Context(), "shop", "", workload.Spec{Name: name, Image: "nginx"},
		state.ServiceOptions{PinnedNode: node, Domains: domains}, h.now)
	if err != nil {
		h.t.Fatal(err)
	}
	return svc
}

func (h *cloudflareHarness) token() {
	h.t.Helper()
	if _, err := h.SaveDNSToken(h.t.Context(), "cftok"); err != nil {
		h.t.Fatal(err)
	}
}

func (h *cloudflareHarness) tunnel(node string) *NodeTunnel {
	h.t.Helper()
	list, err := h.ListNodes(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	for _, n := range list {
		if n.ID == node {
			return n.Tunnel
		}
	}
	return nil
}

func (h *cloudflareHarness) told(node string, routes ...string) *agentv1.DesiredState {
	h.t.Helper()
	doc := &agentv1.DesiredState{NodeId: node, StatusDomains: []string{"status.example.com"}}
	for _, r := range routes {
		doc.Routes = append(doc.Routes, &agentv1.Route{Domain: r})
	}
	if err := h.tunnelState(h.t.Context(), doc); err != nil {
		h.t.Fatal(err)
	}
	return doc
}

func TestTheCacheIsClearedAfterEachDeploy(t *testing.T) {
	ctx := context.Background()
	h := newCloudflare(t, "n1")
	web := h.put("web", "n1", state.Domain{Host: "shop.example.com", Proxied: true, Rules: &state.EdgeRules{Paths: []state.PathRoute{{Path: "/api", Service: "api"}}}},
		state.Domain{Host: "plain.example.com"}, state.Domain{Host: "shop.other.org", Proxied: true})
	api := h.put("api", "n1")
	if wait := h.clearCaches(ctx); wait != cacheInterval || len(h.f.purged) != 0 {
		t.Fatal("no token, and it cleared something")
	}
	h.token()
	h.clearCaches(ctx) // it knows of no clearing before it had a token
	h.f.purged = nil
	h.now = h.now.Add(cacheAgain)
	h.clearCaches(ctx)
	h.f.purged = nil

	done := func(svc state.Service) {
		t.Helper()
		if !h.finishDeploy(ctx, svc, state.DeploySucceeded, "") {
			t.Fatal("the deploy did not finish")
		}
	}
	purged := func() string { return fmt.Sprint(h.f.purged) }

	done(web)
	if wait := h.clearCaches(ctx); purged() != "[[shop.example.com]]" || wait != cacheAgain {
		t.Fatalf("after a deploy: %s, next in %s", purged(), wait)
	}
	h.clearCaches(ctx)
	if len(h.f.purged) != 1 {
		t.Fatalf("cleared again at once: %s", purged())
	}
	// Once more when the containers before it are gone, and then no more.
	h.now = h.now.Add(cacheAgain)
	for range 3 {
		if wait := h.clearCaches(ctx); wait != cacheInterval {
			t.Fatalf("next in %s", wait)
		}
	}
	if len(h.f.purged) != 2 {
		t.Fatalf("a minute later: %s", purged())
	}

	// A path's own service answers part of the domain.
	h.f.purged = nil
	done(api)
	if h.clearCaches(ctx); purged() != "[[shop.example.com]]" {
		t.Fatalf("after a path's deploy: %s", purged())
	}
	// A deploy that fails changes nothing for visitors.
	h.f.purged = nil
	h.now = h.now.Add(cacheAgain)
	h.clearCaches(ctx)
	h.f.purged = nil
	v2 := h.put("web", "n1", append(web.Domains[:0:0], web.Domains...)...)
	spec := v2.Spec
	spec.Image = "nginx:2"
	v2, _, err := h.store.PutService(ctx, "shop", "", spec, state.ServiceOptions{PinnedNode: "n1", Domains: web.Domains}, h.now)
	if err != nil {
		t.Fatal(err)
	}
	h.finishDeploy(ctx, v2, state.DeployFailed, "it crashed")
	if h.clearCaches(ctx); purged() != "[]" {
		t.Fatalf("after a failed deploy: %s", purged())
	}

	// Storing nothing clears what is stored, and then never again.
	yes := true
	if err := h.SetDomainCloudflare(ctx, "shop", "shop.example.com", state.CloudflareChange{NoCache: &yes}); err != nil {
		t.Fatal(err)
	}
	if h.clearCaches(ctx); purged() != "[[shop.example.com]]" {
		t.Fatalf("storing nothing: %s", purged())
	}
}

func TestClearingTheCacheByHand(t *testing.T) {
	ctx := context.Background()
	h := newCloudflare(t, "n1")
	h.put("web", "n1", state.Domain{Host: "shop.example.com", Proxied: true}, state.Domain{Host: "plain.example.com"})
	if err := h.ClearCache(ctx, "shop", "shop.example.com"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("no token: %v", err)
	}
	h.token()
	if err := h.ClearCache(ctx, "shop", "Shop.example.com"); err != nil || fmt.Sprint(h.f.purged) != "[[shop.example.com]]" {
		t.Fatalf("%v, %v", err, h.f.purged)
	}
	for _, x := range [][2]string{{"shop", "plain.example.com"}, {"other", "shop.example.com"}, {"shop", "no.example.com"}} {
		if err := h.ClearCache(ctx, x[0], x[1]); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%v: %v", x, err)
		}
	}
	// It says what the token lacks, there and at the domain, until it works.
	h.f.set(func() { h.f.deny = "purge_cache" })
	if err := h.ClearCache(ctx, "shop", "shop.example.com"); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "Cache Purge:Purge") {
		t.Fatalf("not allowed: %v", err)
	}
	h.reconcileDNS(ctx)
	cacheError := func() string {
		st, err := h.DNSStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range st.Hosts {
			if x.Host == "shop.example.com" {
				return x.CacheError
			}
		}
		return "no such host"
	}
	if !strings.Contains(cacheError(), "Cache Purge:Purge") {
		t.Errorf("the domain says %q", cacheError())
	}
	h.f.set(func() { h.f.deny = "" })
	if err := h.ClearCache(ctx, "shop", "shop.example.com"); err != nil || cacheError() != "" {
		t.Errorf("%v; the domain says %q", err, cacheError())
	}
}

func TestADomainMovesToATunnelAndBack(t *testing.T) {
	ctx := context.Background()
	h := newCloudflare(t, "n1", "n2")
	h.put("web", "n1", state.Domain{Host: "shop.example.com"}, state.Domain{Host: "a.b.example.com"}, state.Domain{Host: "shop.other.org"}, state.Domain{Host: "taken.example.com"})
	h.put("api", "n2", state.Domain{Host: "api.example.com"})
	if _, err := h.EnableTunnel(ctx, "n1", ""); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("no token: %v", err)
	}
	h.token()
	if got := h.f.contents("shop.example.com"); got != "A 203.0.113.1" {
		t.Fatalf("before: %s", got)
	}
	n, err := h.EnableTunnel(ctx, "n1", "")
	if err != nil || n.Tunnel == nil || n.Tunnel.State != TunnelStarting {
		t.Fatalf("%+v, %v", n.Tunnel, err)
	}
	if _, err := h.EnableTunnel(ctx, "n1", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second one: %v", err)
	}
	// Its server runs it; no other server hears of it.
	if tu := h.told("n1").GetProxy().GetTunnel(); tu.GetToken() != "token-of-tunnel-1" {
		t.Fatalf("n1 is told %v", tu)
	}
	if tu := h.told("n2").GetProxy().GetTunnel(); tu != nil {
		t.Fatalf("n2 is told %v", tu)
	}

	// Nothing moves before it is connected.
	h.reconcileDNS(ctx)
	if got := h.f.contents("shop.example.com"); got != "A 203.0.113.1" {
		t.Fatalf("while it starts: %s", got)
	}
	h.f.set(func() { h.f.tunnels["tunnel-1"]["status"] = "healthy" })
	h.reconcileDNS(ctx)
	const through = "CNAME tunnel-1.cfargotunnel.com proxied"
	for host, want := range map[string]string{"shop.example.com": through, "a.b.example.com": "A 203.0.113.1", "api.example.com": "A 203.0.113.2",
		"shop.other.org": "", "taken.example.com": "A 192.0.2.99"} {
		if got := h.f.contents(host); got != want {
			t.Errorf("%s: %s, want %s", host, got, want)
		}
	}
	if h.f.batches != 1 {
		t.Errorf("%d domains changed in one step each", h.f.batches)
	}
	if tu := h.tunnel("n1"); tu.State != TunnelConnected || fmt.Sprint(tu.Domains) != "[shop.example.com]" {
		t.Errorf("tunnel %+v", tu)
	}
	st, _ := h.HostDNSStatus("a.b.example.com")
	if st.Tunnel || st.State != DNSManaged || !strings.Contains(st.Note, "does not use the server's tunnel") {
		t.Errorf("a deep name: %+v", st)
	}
	// Whoever has a certificate for it at Cloudflare says so with the switch.
	yes := true
	if err := h.SetDomainCloudflare(ctx, "shop", "a.b.example.com", state.CloudflareChange{Proxied: &yes}); err != nil {
		t.Fatal(err)
	}
	h.reconcileDNS(ctx)
	if st, _ = h.HostDNSStatus("a.b.example.com"); !st.Tunnel || h.f.contents("a.b.example.com") != through || !strings.Contains(st.Note, "security warning") {
		t.Errorf("a deep name with the switch: %+v, %s", st, h.f.contents("a.b.example.com"))
	}
	if p, err := h.ProjectDNS(ctx, "shop"); err != nil || !p.Configured || len(p.Hosts) != 5 || len(p.Zones) != 0 {
		t.Errorf("the project's: %+v, %v", p, err)
	}
	if p, err := h.ProjectDNS(ctx, "other"); err != nil || len(p.Hosts) != 0 {
		t.Errorf("another project's: %+v, %v", p, err)
	}
	if st, _ = h.HostDNSStatus("shop.example.com"); !st.Tunnel || st.Note != "" || st.State != DNSManaged {
		t.Errorf("shop: %+v", st)
	}

	// The certificate goes only when no resolver remembers the address.
	if no := h.told("n1", "shop.example.com").GetProxy().GetNoCertificates(); len(no) != 0 {
		t.Errorf("no certificate at once for %v", no)
	}
	h.now = h.now.Add(certificateGrace)
	if no := h.told("n1", "shop.example.com", "shop.other.org").GetProxy().GetNoCertificates(); fmt.Sprint(no) != "[shop.example.com]" {
		t.Errorf("no certificate for %v", no)
	}
	if no := h.told("n2", "api.example.com").GetProxy().GetNoCertificates(); len(no) != 0 {
		t.Errorf("n2: no certificate for %v", no)
	}

	// Cloudflare's API being away moves nothing, and neither does a tunnel
	// that is away for a while: there is nowhere better.
	h.f.set(func() { h.f.down = true })
	h.reconcileDNS(ctx)
	if tu := h.tunnel("n1"); tu.State != TunnelConnected {
		t.Errorf("while the API is away: %+v", tu)
	}
	h.f.set(func() { h.f.down = false; h.f.tunnels["tunnel-1"]["status"] = "down" })
	h.reconcileDNS(ctx)
	if got := h.f.contents("shop.example.com"); got != through {
		t.Errorf("while it is down: %s", got)
	}
	if tu := h.tunnel("n1"); tu.State != TunnelDisconnected || tu.Message == "" {
		t.Errorf("while it is down: %+v", tu)
	}
	if err := h.DeleteDNSToken(ctx); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("the token of a running tunnel: %v", err)
	}

	// Back: the domains leave first, then the server hangs up, then it goes.
	if err := h.DisableTunnel(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	if tu := h.told("n1").GetProxy().GetTunnel(); tu == nil {
		t.Error("it is stopped while domains still lead to it")
	}
	h.f.set(func() { h.f.tunnels["tunnel-1"]["busy"] = "yes" })
	h.reconcileDNS(ctx)
	if got := h.f.contents("shop.example.com"); got != "A 203.0.113.1" {
		t.Errorf("back: %s", got)
	}
	if tu := h.told("n1", "shop.example.com").GetProxy(); tu.GetTunnel() != nil || len(tu.GetNoCertificates()) != 0 {
		t.Errorf("back: the server is told %v", tu)
	}
	if tu := h.tunnel("n1"); tu == nil || tu.State != TunnelStopping {
		t.Errorf("while it hangs up: %+v", tu)
	}
	h.f.set(func() { h.f.tunnels["tunnel-1"]["busy"] = "" })
	h.reconcileDNS(ctx)
	if len(h.f.tunnels) != 0 || h.tunnel("n1") != nil {
		t.Errorf("left at Cloudflare: %v", h.f.tunnels)
	}
	if err := h.DisableTunnel(ctx, "n1"); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("a tunnel that is gone: %v", err)
	}
}

// A service on several servers.
func TestReplicasAndTunnels(t *testing.T) {
	h := newCloudflare(t)
	zone := cloudflare.Zone{ID: "z1", Name: "example.com", Account: cloudflare.Account{ID: "a1"}}
	tun := func(node, id, account string) state.Tunnel {
		return state.Tunnel{NodeID: node, TunnelID: id, AccountID: account}
	}
	h.dns.tunnels = map[string]seenTunnel{"t1": {up: true}, "t2": {up: true}, "t3": {}}
	both := map[string]state.Tunnel{"n1": tun("n1", "t1", "a1"), "n2": tun("n2", "t2", "a1"), "n3": tun("n3", "t3", "a1"), "n4": tun("n4", "t1", "a9")}
	for name, tc := range map[string]struct {
		nodes  []string
		now    string
		target string
		ok     bool
	}{
		"both have one":            {[]string{"n1", "n2"}, "", "t1.cfargotunnel.com", true},
		"it stays where it is":     {[]string{"n1", "n2"}, "t2.cfargotunnel.com", "t2.cfargotunnel.com", true},
		"one of them is down":      {[]string{"n3", "n2"}, "t3.cfargotunnel.com", "t2.cfargotunnel.com", true},
		"all are down":             {[]string{"n3"}, "", "", true},
		"one has none":             {[]string{"n1", "n9"}, "", "", false},
		"another account's":        {[]string{"n4"}, "", "", true},
		"one of another account's": {[]string{"n4", "n2"}, "", "t2.cfargotunnel.com", true},
	} {
		target, message, _, ok := h.throughTunnel(tc.nodes, both, zone, tc.now)
		if target != tc.target || ok != tc.ok || (message != "") != (ok && target == "") {
			t.Errorf("%s: %q %q %v", name, target, message, ok)
		}
	}
	// With a server that has none, only that one gets visitors directly.
	host := managedHost{PublicHost: state.PublicHost{Host: "shop.example.com", NodeIDs: []string{"n1", "n9"}}}
	_, want := h.hostRecords(host, []cloudflare.Zone{zone}, map[string]state.NodeAddress{"n1": {IPv4: "203.0.113.1"}, "n9": {IPv4: "203.0.113.9"}}, both, nil)
	if len(want) != 1 || want[0].Content != "203.0.113.9" {
		t.Errorf("records %+v", want)
	}
}

// Whether the token may make tunnels is known before somebody tries.
func TestMayTunnel(t *testing.T) {
	ctx := context.Background()
	h := newCloudflare(t, "n1")
	may := func() string {
		t.Helper()
		st, err := h.DNSStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.Tunnels == nil {
			return "unknown"
		}
		return fmt.Sprint(*st.Tunnels)
	}
	if got := may(); got != "unknown" {
		t.Errorf("without a token: %s", got)
	}
	h.f.set(func() { h.f.deny = "cfd_tunnel" })
	h.token()
	if got := may(); got != "false" {
		t.Errorf("a token that may not: %s", got)
	}
	// Somebody gives the token the permission at Cloudflare. It is seen in a
	// while, or at once if they say so.
	h.f.set(func() { h.f.deny = "" })
	h.reconcileDNS(ctx)
	if got := may(); got != "false" {
		t.Errorf("it asks on every pass: %s", got)
	}
	h.now = h.now.Add(zonesTTL)
	h.reconcileDNS(ctx)
	if got := may(); got != "true" {
		t.Errorf("once it may: %s", got)
	}
	h.f.set(func() { h.f.deny, h.f.accounts = "cfd_tunnel", 2 })
	if st, err := h.CheckDNS(ctx); err != nil || len(st.Zones) != 2 || st.Tunnels == nil || *st.Tunnels {
		t.Errorf("looking again: %+v, %v", st, err)
	}
	h.f.set(func() { h.f.deny, h.f.down = "", true })
	h.token()
	if got := may(); got != "unknown" {
		t.Errorf("while Cloudflare does not answer: %s", got)
	}
	if err := h.DeleteDNSToken(ctx); err != nil {
		t.Fatal(err)
	}
	if got := may(); got != "unknown" {
		t.Errorf("without a token again: %s", got)
	}
	if _, err := h.CheckDNS(ctx); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("looking without a token: %v", err)
	}
}

func TestATunnelThatCannotBeMade(t *testing.T) {
	ctx := context.Background()
	h := newCloudflare(t, "n1")
	h.f.accounts = 2
	h.token()
	if _, err := h.EnableTunnel(ctx, "nope", ""); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("no such server: %v", err)
	}
	if _, err := h.EnableTunnel(ctx, "n1", ""); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "Ada (a1), Bob (a2)") {
		t.Errorf("two accounts: %v", err)
	}
	h.f.set(func() { h.f.deny = "cfd_tunnel" })
	if _, err := h.EnableTunnel(ctx, "n1", "a1"); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "Cloudflare Tunnel:Edit") {
		t.Errorf("not allowed: %v", err)
	}
	h.f.set(func() { h.f.deny = "/token" })
	if _, err := h.EnableTunnel(ctx, "n1", "a1"); err == nil || len(h.f.tunnels) != 0 {
		t.Errorf("no token: %v, left %v", err, h.f.tunnels)
	}
	h.f.set(func() { h.f.deny = "" })
	h.hub.runsTunnel("n1", false)
	if _, err := h.EnableTunnel(ctx, "n1", "a1"); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "too old") {
		t.Errorf("an old agent: %v", err)
	}
	h.hub.runsTunnel("n1", true)
	if _, err := h.EnableTunnel(ctx, "n1", "a1"); err != nil {
		t.Fatal(err)
	}
	// One that never connects says what to look at.
	h.now = h.now.Add(tunnelPatience + time.Minute)
	h.reconcileDNS(ctx)
	if tu := h.tunnel("n1"); tu.State != TunnelFailed || !strings.Contains(tu.Message, "7844") {
		t.Errorf("tunnel %+v", tu)
	}
	// Removing its server takes it away at Cloudflare too.
	if err := h.RemoveNode(ctx, "n1", nil); err != nil {
		t.Fatal(err)
	}
	h.reconcileDNS(ctx)
	if len(h.f.tunnels) != 0 {
		t.Errorf("left at Cloudflare: %v", h.f.tunnels)
	}
}

// The dashboard's own domain moves too, but only dokd's own server may say
// that it serves it.
func TestTheDashboardThroughATunnel(t *testing.T) {
	ctx := context.Background()
	h := newCloudflare(t, "n1")
	from := func(addr string) context.Context {
		a, err := net.ResolveTCPAddr("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		return peer.NewContext(ctx, &peer.Peer{Addr: a})
	}
	if !fromHere(from("127.0.0.1:5000")) || !fromHere(from("[::1]:5000")) || fromHere(from("203.0.113.9:5000")) || fromHere(ctx) {
		t.Error("who is on this machine")
	}
	h.token()
	if err := h.store.SetNodeDashboard(ctx, "n1", "dok.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveStatusPage(ctx, state.StatusPage{Slug: "main", Title: "Status", Domain: "status.example.com"}, h.now); err != nil {
		t.Fatal(err)
	}
	h.reconcileDNS(ctx)
	if got := h.f.contents("dok.example.com") + h.f.contents("status.example.com"); got != "" {
		t.Fatalf("without a tunnel their records are not DokForge's: %s", got)
	}
	if _, err := h.EnableTunnel(ctx, "n1", ""); err != nil {
		t.Fatal(err)
	}
	h.f.set(func() { h.f.tunnels["tunnel-1"]["status"] = "healthy" })
	h.reconcileDNS(ctx)
	for host, kind := range map[string]string{"dok.example.com": "dashboard", "status.example.com": "status_page"} {
		if st, _ := h.HostDNSStatus(host); st.Kind != kind || !st.Tunnel || !strings.HasPrefix(h.f.contents(host), "CNAME tunnel-1") {
			t.Errorf("%s: %+v, %s", host, st, h.f.contents(host))
		}
	}
	h.now = h.now.Add(certificateGrace)
	if no := h.told("n1").GetProxy().GetNoCertificates(); fmt.Sprint(no) != "[dok.example.com status.example.com]" {
		t.Errorf("no certificate for %v", no)
	}
	// Turned off, they lead to the server again.
	if err := h.DisableTunnel(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	h.reconcileDNS(ctx)
	if got := h.f.contents("dok.example.com"); got != "A 203.0.113.1" {
		t.Errorf("back: %s", got)
	}
}
