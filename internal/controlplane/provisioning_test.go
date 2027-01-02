package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/cloud"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// fakeClouds is Hetzner under /hetzner and Cloudflare under /cf.
type fakeClouds struct {
	mu       sync.Mutex
	userData string
	servers  map[string]bool // Hetzner server IDs that exist
	deleted  []string
	records  map[string]map[string]any // Cloudflare records by ID
	nextID   int
	puts     int
	noList   bool // cannot list a whole zone
	// making is how Hetzner takes an order: refuse; lost, which makes it and
	// says nothing of use; or down, which does not.
	making string
	marks  map[string]string // the marker on each server, by its ID
	cloudflareExtras
}

func newFakeClouds(t *testing.T) (*fakeClouds, *httptest.Server) {
	f := &fakeClouds{servers: map[string]bool{}, marks: map[string]string{}, records: map[string]map[string]any{
		"foreign": {"id": "foreign", "type": "A", "name": "taken.example.com", "content": "192.0.2.99", "proxied": false},
	}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeClouds) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	auth := r.Header.Get("Authorization")
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/hetzner/"):
		if auth != "Bearer htok" {
			w.WriteHeader(http.StatusUnauthorized)
			reply(map[string]any{"error": map[string]any{"message": "unable to authenticate"}})
			return
		}
		path = strings.TrimPrefix(path, "/hetzner")
		switch {
		case path == "/ssh_keys":
			reply(map[string]any{"ssh_keys": []any{}})
		case path == "/locations":
			reply(map[string]any{"locations": []any{map[string]any{"name": "fsn1", "city": "Falkenstein", "country": "DE"}}})
		case path == "/server_types":
			reply(map[string]any{"server_types": []any{map[string]any{"name": "cx22", "cores": 2, "memory": 4.0, "disk": 40, "architecture": "x86",
				"prices": []any{map[string]any{"location": "fsn1", "price_monthly": map[string]any{"gross": "4.5100"}}}}}})
		case path == "/servers" && r.Method == http.MethodPost:
			var body struct {
				UserData string            `json:"user_data"`
				Labels   map[string]string `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if f.making == "refuse" {
				w.WriteHeader(http.StatusForbidden)
				reply(map[string]any{"error": map[string]any{"code": "resource_limit_exceeded", "message": "server limit reached"}})
				return
			}
			if f.making == "down" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			f.userData = body.UserData
			f.nextID++
			id := fmt.Sprint(100 + f.nextID)
			f.servers[id] = true
			f.marks[id] = body.Labels["dokforge-id"]
			if f.making == "lost" {
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			reply(map[string]any{"server": map[string]any{"id": 100 + f.nextID, "name": "x", "status": "initializing",
				"public_net": map[string]any{"ipv4": map[string]any{"ip": "203.0.113.20"}, "ipv6": map[string]any{"ip": "2001:db8:1::/64"}}}})
		case path == "/servers":
			found := []any{}
			for id, mark := range f.marks {
				if n, err := strconv.Atoi(id); err == nil && f.servers[id] && r.URL.Query().Get("label_selector") == "dokforge-id=="+mark {
					found = append(found, map[string]any{"id": n, "status": "running",
						"public_net": map[string]any{"ipv4": map[string]any{"ip": "203.0.113.20"}, "ipv6": map[string]any{"ip": "2001:db8:1::/64"}}})
				}
			}
			reply(map[string]any{"servers": found})
		case strings.HasPrefix(path, "/servers/"):
			id := strings.TrimPrefix(path, "/servers/")
			if !f.servers[id] {
				w.WriteHeader(http.StatusNotFound)
				reply(map[string]any{"error": map[string]any{"code": "not_found", "message": "not found"}})
				return
			}
			if r.Method == http.MethodDelete {
				delete(f.servers, id)
				f.deleted = append(f.deleted, id)
				reply(map[string]any{"action": map[string]any{}})
				return
			}
			reply(map[string]any{"server": map[string]any{"id": id, "status": "running",
				"public_net": map[string]any{"ipv4": map[string]any{"ip": "203.0.113.20"}, "ipv6": map[string]any{"ip": "2001:db8:1::/64"}}}})
		default:
			http.NotFound(w, r)
		}
	case strings.HasPrefix(path, "/cf/"):
		ok := func(result any) {
			reply(map[string]any{"success": true, "result": result, "result_info": map[string]any{"page": 1, "total_pages": 1}})
		}
		if auth != "Bearer cftok" {
			w.WriteHeader(http.StatusForbidden)
			reply(map[string]any{"success": false, "errors": []any{map[string]any{"code": 9109, "message": "Invalid access token"}}})
			return
		}
		path = strings.TrimPrefix(path, "/cf")
		switch {
		case path == "/user/tokens/verify":
			ok(map[string]any{"status": "active"})
		case path == "/zones":
			ok(f.zoneList())
		case path == "/zones/z1/dns_records" && f.noList && !r.URL.Query().Has("name"):
			w.WriteHeader(http.StatusInternalServerError)
			reply(map[string]any{"success": false})
		case path == "/zones/z1/dns_records" && r.Method == http.MethodGet:
			var out []any
			for _, rec := range f.records {
				if name := r.URL.Query().Get("name"); name == "" || rec["name"] == name {
					out = append(out, rec)
				}
			}
			ok(out)
		case path == "/zones/z1/dns_records" && r.Method == http.MethodPost:
			var rec map[string]any
			_ = json.NewDecoder(r.Body).Decode(&rec)
			if msg := f.add(rec); msg != "" {
				w.WriteHeader(http.StatusBadRequest)
				reply(map[string]any{"success": false, "errors": []any{map[string]any{"code": 81053, "message": msg}}})
				return
			}
			ok(rec)
		case strings.HasPrefix(path, "/zones/z1/dns_records/") && !strings.HasSuffix(path, "/batch"):
			id := strings.TrimPrefix(path, "/zones/z1/dns_records/")
			if r.Method == http.MethodDelete {
				delete(f.records, id)
				ok(map[string]any{"id": id})
				return
			}
			var rec map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &rec)
			rec["id"] = id
			f.records[id] = rec
			f.puts++
			ok(rec)
		default:
			f.serveExtras(w, r, path, ok)
		}
	default:
		http.NotFound(w, r)
	}
}

// token is the join token in the last server's user data.
func (f *fakeClouds) token() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	rest := f.userData[strings.Index(f.userData, "--token ")+len("--token "):]
	return strings.TrimSuffix(strings.Fields(rest)[0], ";")
}

func (f *fakeClouds) recordsFor(name string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, r := range f.records {
		if r["name"] == name {
			out = append(out, r)
		}
	}
	return out
}

func provisioningCP(t *testing.T, srv *httptest.Server, now func() time.Time) *ControlPlane {
	cp := newControlPlane(t, now)
	cp.cloudBase = map[string]string{cloud.Hetzner: srv.URL + "/hetzner", cloud.DigitalOcean: srv.URL + "/do"}
	cp.cloudflareAPI = srv.URL + "/cf"
	cp.cloudHTTP = srv.Client()
	cp.acmeDirectory = srv.URL + "/no-acme"
	return cp
}

func TestCloudServerLifecycle(t *testing.T) {
	ctx := context.Background()
	f, srv := newFakeClouds(t)
	clock := time.Now()
	var mu sync.Mutex
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	cp := provisioningCP(t, srv, now)

	req := CreateCloudServerRequest{Provider: cloud.Hetzner, Name: "web-1", Region: "fsn1", Size: "cx22"}
	if _, err := cp.CreateCloudServer(ctx, req); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("no token: %v", err)
	}
	if err := cp.SaveCloudToken(ctx, cloud.Hetzner, "wrong"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad token: %v", err)
	}
	if err := cp.SaveCloudToken(ctx, cloud.Hetzner, "htok"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateCloudServer(ctx, CreateCloudServerRequest{Provider: cloud.Hetzner, Name: "web-1", Region: "nowhere", Size: "cx22"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad region: %v", err)
	}
	c, err := cp.CreateCloudServer(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != state.CloudBooting || c.Monthly != 4.51 || c.Currency != "EUR" || c.Image != "ubuntu-24.04" || c.IPv4 != "203.0.113.20" {
		t.Fatalf("created %+v", c)
	}
	if !strings.Contains(f.userData, "join --server panel.example.com:7443 --token ") || strings.Contains(f.userData, "sudo") {
		t.Fatalf("user data %q", f.userData)
	}
	if _, err := cp.CreateCloudServer(ctx, req); !errors.Is(err, ErrConflict) {
		t.Fatalf("same name: %v", err)
	}

	// It joins with the token in its user data.
	tok, err := jointoken.Parse(f.token())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, tok.ID, tok.Secret, now(), state.Node{ID: "n-cloud", EnrolledAt: now()}); err != nil {
		t.Fatal(err)
	}
	c, _ = cp.store.CloudServer(ctx, "web-1")
	if c.Status != state.CloudReady || c.NodeID != "n-cloud" {
		t.Fatalf("joined %+v", c)
	}
	if err := cp.RemoveCloudServer(ctx, c.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("remove a joined server directly: %v", err)
	}

	// A removed server waits for its services to run elsewhere.
	enrollTestNode(t, cp, "n-hand")
	if _, err := cp.store.CreateProject(ctx, "shop", now()); err != nil {
		t.Fatal(err)
	}
	svc, _, err := cp.store.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, state.ServiceOptions{PinnedNode: "n-hand"}, now())
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.store.UpdateCloudServer(ctx, c, now()); err != nil {
		t.Fatal(err)
	}
	cp.afterRemoveNode(ctx, &c, []serviceKey{{svc.Project, svc.Environment, svc.Name}}, false)
	if c, _ = cp.store.CloudServer(ctx, "web-1"); c.Status != state.CloudDestroying {
		t.Fatalf("removed %+v", c)
	}
	cp.cloudPass(ctx)
	if f.servers[c.ProviderID] != true {
		t.Fatal("destroyed before its services moved")
	}
	cp.reports.set("n-hand", &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{
		{Name: svc.WorkloadName(), State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING}}}, now())
	cp.cloudPass(ctx)
	if _, err := cp.store.CloudServer(ctx, "web-1"); !errors.Is(err, state.ErrNotFound) || len(f.deleted) != 1 {
		c, _ = cp.store.CloudServer(ctx, "web-1")
		t.Fatalf("not destroyed: %v %v %+v", err, f.deleted, c)
	}

	// A server that never joins fails after the timeout, and can be destroyed.
	c2, err := cp.CreateCloudServer(ctx, CreateCloudServerRequest{Provider: cloud.Hetzner, Name: "web-2", Region: "fsn1", Size: "cx22"})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	clock = clock.Add(CloudJoinTimeout + time.Minute)
	mu.Unlock()
	cp.cloudPass(ctx)
	if c2, _ = cp.store.CloudServer(ctx, "web-2"); c2.Status != state.CloudFailed || !strings.Contains(c2.Message, "did not join") {
		t.Fatalf("timed out %+v", c2)
	}
	if err := cp.RemoveCloudServer(ctx, "web-2"); err != nil {
		t.Fatal(err)
	}
	if len(f.deleted) != 2 {
		t.Fatalf("deleted %v", f.deleted)
	}

	// Removing a joined server with nothing on it destroys it at once;
	// detaching keeps it.
	for _, keep := range []bool{false, true} {
		name := fmt.Sprint("keep-", keep)
		c3, err := cp.CreateCloudServer(ctx, CreateCloudServerRequest{Provider: cloud.Hetzner, Name: name, Region: "fsn1", Size: "cx22"})
		if err != nil {
			t.Fatal(err)
		}
		tok, _ := jointoken.Parse(f.token())
		if _, err := cp.store.EnrollNode(ctx, tok.ID, tok.Secret, now(), state.Node{ID: "n-" + name, EnrolledAt: now()}); err != nil {
			t.Fatal(err)
		}
		remove := cp.RemoveNode
		if keep {
			remove = cp.DetachNode
		}
		if err := remove(ctx, "n-"+name, nil); err != nil {
			t.Fatal(err)
		}
		cp.cloudPass(ctx)
		if _, err := cp.store.CloudServer(ctx, name); !errors.Is(err, state.ErrNotFound) {
			t.Fatalf("keep=%v: still known: %v", keep, err)
		}
		f.mu.Lock()
		exists := f.servers[c3.ProviderID]
		f.mu.Unlock()
		if exists != keep {
			t.Fatalf("keep=%v: server still exists=%v", keep, exists)
		}
	}
}

func TestDNSRecords(t *testing.T) {
	ctx := context.Background()
	f, srv := newFakeClouds(t)
	cp := provisioningCP(t, srv, nil)
	enrollTestNode(t, cp, "n1")
	if _, err := cp.store.SetNodeMesh(ctx, "n1", "key", "203.0.113.5:51820", 64); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.CreateProject(ctx, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	put := func(domains ...state.Domain) {
		t.Helper()
		if _, _, err := cp.store.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
			state.ServiceOptions{PinnedNode: "n1", Domains: domains}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	put(state.Domain{Host: "shop.example.com", Proxied: true}, state.Domain{Host: "taken.example.com"}, state.Domain{Host: "shop.other.org"})

	if _, err := cp.SaveDNSToken(ctx, "nope"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("bad token: %v", err)
	}
	st, err := cp.SaveDNSToken(ctx, "cftok")
	if err != nil {
		t.Fatal(err)
	}
	byHost := map[string]HostDNS{}
	for _, h := range st.Hosts {
		byHost[h.Host] = h
	}
	if h := byHost["shop.example.com"]; h.State != DNSManaged || len(h.Records) != 1 || h.Records[0] != "A 203.0.113.5" || h.Zone != "example.com" {
		t.Fatalf("shop %+v", h)
	}
	if h := byHost["taken.example.com"]; h.State != DNSConflict || !strings.Contains(h.Message, "192.0.2.99") {
		t.Fatalf("taken %+v", h)
	}
	if byHost["shop.other.org"].State != DNSNoZone {
		t.Fatalf("other %+v", byHost["shop.other.org"])
	}
	recs := f.recordsFor("shop.example.com")
	if len(recs) != 1 || recs[0]["proxied"] != true || recs[0]["comment"] != "Managed by DokForge" || recs[0]["content"] != "203.0.113.5" {
		t.Fatalf("records %+v", recs)
	}

	// Turning the proxy off updates the record.
	put(state.Domain{Host: "shop.example.com"}, state.Domain{Host: "taken.example.com"})
	cp.reconcileDNS(ctx)
	if recs = f.recordsFor("shop.example.com"); len(recs) != 1 || recs[0]["proxied"] != false || f.puts != 1 {
		t.Fatalf("proxy off %+v", recs)
	}
	// Removing the domain deletes DokForge's record, never the foreign one.
	put(state.Domain{Host: "taken.example.com"})
	cp.reconcileDNS(ctx)
	if len(f.recordsFor("shop.example.com")) != 0 || len(f.recordsFor("taken.example.com")) != 1 {
		t.Fatalf("after removal %+v", f.records)
	}
	if recs, _ := cp.store.DNSRecords(ctx); len(recs) != 0 {
		t.Fatalf("owned %+v", recs)
	}
	if err := cp.DeleteDNSToken(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := cp.DNSStatus(ctx); st.Configured {
		t.Fatal("still configured")
	}
}

// What people change at Cloudflare is seen on the next regular look.
func TestDNSRecordsChangedAtCloudflare(t *testing.T) {
	ctx := context.Background()
	f, srv := newFakeClouds(t)
	now := time.Now()
	cp := provisioningCP(t, srv, func() time.Time { return now })
	enrollTestNode(t, cp, "n1")
	address := func(ip string) {
		t.Helper()
		if _, err := cp.store.SetNodeMesh(ctx, "n1", "key", ip+":51820", 64); err != nil {
			t.Fatal(err)
		}
	}
	address("203.0.113.5")
	if _, err := cp.store.CreateProject(ctx, "shop", now); err != nil {
		t.Fatal(err)
	}
	put := func(domains ...state.Domain) {
		t.Helper()
		if _, _, err := cp.store.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
			state.ServiceOptions{PinnedNode: "n1", Domains: domains}, now); err != nil {
			t.Fatal(err)
		}
	}
	const host = "shop.example.com"
	put(state.Domain{Host: host})
	if _, err := cp.SaveDNSToken(ctx, "cftok"); err != nil {
		t.Fatal(err)
	}
	edit := func(change func(rec map[string]any)) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		for id, rec := range f.records {
			if rec["name"] == host {
				if change == nil {
					delete(f.records, id)
				} else {
					change(rec)
				}
			}
		}
	}
	look := func() HostDNS {
		t.Helper()
		now = now.Add(dnsInterval)
		cp.reconcileDNS(ctx)
		h, ok := cp.HostDNSStatus(host)
		if !ok {
			t.Fatal("nothing known")
		}
		return h
	}
	is := func(content string, proxied bool) {
		t.Helper()
		if r := f.recordsFor(host); len(r) != 1 || r[0]["content"] != content || r[0]["proxied"] != proxied {
			t.Fatalf("records %+v", r)
		}
	}

	// Deleted: it is made again.
	edit(nil)
	if h := look(); h.State != DNSManaged {
		t.Fatalf("%+v", h)
	}
	is("203.0.113.5", false)

	// Changed: theirs, also on a pass that does not look, until they delete it.
	edit(func(r map[string]any) { r["content"] = "192.0.2.1" })
	for range 2 {
		if h := look(); h.State != DNSConflict || !strings.Contains(h.Message, "A 192.0.2.1") {
			t.Fatalf("%+v", h)
		}
		cp.reconcileDNS(ctx)
		if h, _ := cp.HostDNSStatus(host); h.State != DNSConflict {
			t.Fatalf("%+v", h)
		}
	}
	is("192.0.2.1", false)
	edit(nil)
	f.mu.Lock()
	f.add(map[string]any{"type": "A", "name": host, "content": "192.0.2.2", "proxied": false})
	f.mu.Unlock()
	if h := look(); h.State != DNSConflict || !strings.Contains(h.Message, "A 192.0.2.2") {
		t.Fatalf("made again by hand: %+v", h)
	}
	edit(nil)
	look()
	is("203.0.113.5", false)

	// Changed to where its server is now: that is what DokForge wants too.
	edit(func(r map[string]any) { r["content"] = "203.0.113.6" })
	address("203.0.113.6")
	if h := look(); h.State != DNSManaged || !slices.Equal(h.Records, []string{"A 203.0.113.6"}) {
		t.Fatalf("%+v", h)
	}
	is("203.0.113.6", false)

	// Only the proxy: a note, and the switch here still works.
	edit(func(r map[string]any) { r["proxied"] = true })
	if h := look(); h.State != DNSManaged || !strings.Contains(h.Note, "turned on") {
		t.Fatalf("%+v", h)
	}
	is("203.0.113.6", true)
	put(state.Domain{Host: host, Proxied: true})
	if h := look(); h.State != DNSManaged || h.Note != "" {
		t.Fatalf("%+v", h)
	}
	is("203.0.113.6", true)

	// A list that cannot be read changes nothing.
	edit(nil)
	f.mu.Lock()
	f.noList = true
	f.mu.Unlock()
	if h := look(); h.State != DNSManaged || len(f.recordsFor(host)) != 0 {
		t.Fatalf("%+v", h)
	}
	f.mu.Lock()
	f.noList = false
	f.mu.Unlock()
	look()
	is("203.0.113.6", true)

	// Made, but dokd stopped before it wrote that down.
	records, err := cp.store.DNSRecords(ctx)
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	if err := cp.store.DeleteDNSRecord(ctx, records[0]); err != nil {
		t.Fatal(err)
	}
	if h := look(); h.State != DNSManaged {
		t.Fatalf("%+v", h)
	}
	if again, err := cp.store.DNSRecords(ctx); err != nil || len(again) != 1 || again[0].RecordID != records[0].RecordID {
		t.Fatalf("%+v, %v", again, err)
	}

	// A record somebody changed stays when the domain goes.
	edit(func(r map[string]any) { r["content"] = "192.0.2.3" })
	look()
	put()
	cp.reconcileDNS(ctx)
	is("192.0.2.3", true)
	if left, err := cp.store.DNSRecords(ctx); err != nil || len(left) != 0 {
		t.Fatalf("%+v, %v", left, err)
	}
}

func TestWildcardCertificates(t *testing.T) {
	ctx := context.Background()
	_, srv := newFakeClouds(t)
	cp := provisioningCP(t, srv, nil)
	if _, err := cp.AddWildcard(ctx, "*.apps.example.com"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("no DNS token: %v", err)
	}
	if _, err := cp.SaveDNSToken(ctx, "cftok"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"apps.example.com", "*.*.example.com", "*.apps.other.org"} {
		if _, err := cp.AddWildcard(ctx, bad); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	w, err := cp.AddWildcard(ctx, "*.Apps.example.com")
	if err != nil || w.Name != "*.apps.example.com" || w.Status != "pending" {
		t.Fatalf("added %+v %v", w, err)
	}

	// A preview domain in a zone gets its wildcard; issuing fails here and
	// is tried again later.
	if _, err := cp.store.CreateProject(ctx, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.SetPreviewSettings(ctx, "shop", &state.PreviewSettings{Domain: "preview.example.com"}); err != nil {
		t.Fatal(err)
	}
	cp.certPass(ctx)
	list, _ := cp.Wildcards(ctx)
	if len(list) != 2 || list[1].Name != "*.preview.example.com" || !list[1].Auto || list[1].Status != "failed" || list[1].NextTry == nil {
		t.Fatalf("wildcards %+v", list)
	}

	// An issued certificate goes to the servers whose routes it covers.
	exp := time.Now().Add(60 * 24 * time.Hour)
	if err := cp.store.SaveWildcardCert(ctx, "*.apps.example.com", "CERT", "KEY", exp, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc := &agentv1.DesiredState{Routes: []*agentv1.Route{{Domain: "web.apps.example.com"}}}
	if err := cp.certificateState(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if c := doc.GetProxy().GetCertificates(); len(c) != 1 || c[0].GetKeyPem() != "KEY" || c[0].GetNames()[0] != "*.apps.example.com" {
		t.Fatalf("certificates %+v", c)
	}
	doc = &agentv1.DesiredState{Routes: []*agentv1.Route{{Domain: "a.b.apps.example.com"}, {Domain: "shop.example.com"}}}
	_ = cp.certificateState(ctx, doc)
	if len(doc.GetProxy().GetCertificates()) != 0 {
		t.Fatalf("certificate sent to a server that does not need it")
	}
	// The server with the dashboard needs it for that, though no route says so.
	enrollTestNode(t, cp, "n1")
	if err := cp.store.SetNodeDashboard(ctx, "n1", "panel.apps.example.com"); err != nil {
		t.Fatal(err)
	}
	for node, want := range map[string]int{"n1": 1, "n2": 0} {
		doc = &agentv1.DesiredState{NodeId: node}
		if err := cp.certificateState(ctx, doc); err != nil || len(doc.GetProxy().GetCertificates()) != want {
			t.Fatalf("%s got %d certificates, %v", node, len(doc.GetProxy().GetCertificates()), err)
		}
	}
	if err := cp.RenewWildcard(ctx, "*.apps.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := cp.RemoveWildcard(ctx, "*.apps.example.com"); err != nil {
		t.Fatal(err)
	}
	if list, _ := cp.Wildcards(ctx); len(list) != 1 {
		t.Fatalf("after removal %+v", list)
	}
}

func TestReachableEndpoint(t *testing.T) {
	for ep, ok := range map[string]bool{
		"panel.example.com:7443": true, "203.0.113.5:7443": true, "[2001:db8::1]:7443": true,
		"localhost:7443": false, "127.0.0.1:7443": false, "10.0.0.2:7443": false, "DESKTOP-ABC:7443": false, "box.local:7443": false,
	} {
		if err := reachableEndpoint(ep); (err == nil) != ok {
			t.Errorf("%s: %v", ep, err)
		}
	}
}
