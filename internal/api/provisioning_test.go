package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/cloud"
	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

type provisioningFake struct {
	tokens   map[string]string
	created  controlplane.CreateCloudServerRequest
	removed  []string
	detached []string
	dnsToken string
	certs    []string
	renewed  string
	proxied  string
	cleared  string
	tunnel   string
}

func (f *fakeControlPlane) SetDomainCloudflare(_ context.Context, project, host string, ch state.CloudflareChange) error {
	if project != "shop" {
		return controlplane.ErrNotFound
	}
	word := func(b *bool) string {
		if b == nil {
			return "-"
		}
		return map[bool]string{true: "on", false: "off"}[*b]
	}
	f.prov.proxied = host + "=" + word(ch.Proxied) + "," + word(ch.NoCache)
	return nil
}

func (f *fakeControlPlane) ClearCache(_ context.Context, project, host string) error {
	if project != "shop" {
		return controlplane.ErrNotFound
	}
	f.prov.cleared = host
	return nil
}

func (f *fakeControlPlane) ProjectDNS(_ context.Context, project string) (controlplane.DNSStatus, error) {
	return controlplane.DNSStatus{Hosts: []controlplane.HostDNS{{Host: "shop.example.com", Project: project}}}, nil
}

func (f *fakeControlPlane) EnableTunnel(_ context.Context, nodeID, account string) (controlplane.NodeStatus, error) {
	f.prov.tunnel = nodeID + "@" + account
	return controlplane.NodeStatus{Tunnel: &controlplane.NodeTunnel{State: controlplane.TunnelStarting}}, nil
}

func (f *fakeControlPlane) DisableTunnel(_ context.Context, nodeID string) error {
	f.prov.tunnel = ""
	return nil
}

func (f *fakeControlPlane) DetachNode(_ context.Context, id string, _ []string) error {
	f.prov.detached = append(f.prov.detached, id)
	return nil
}

func (f *fakeControlPlane) CloudTokens(context.Context) ([]state.CloudToken, error) {
	var out []state.CloudToken
	for p := range f.prov.tokens {
		out = append(out, state.CloudToken{Provider: p})
	}
	return out, nil
}

func (f *fakeControlPlane) SaveCloudToken(_ context.Context, provider, token string) error {
	if token == "bad" {
		return &invalidArg{}
	}
	if f.prov.tokens == nil {
		f.prov.tokens = map[string]string{}
	}
	f.prov.tokens[provider] = token
	return nil
}

func (f *fakeControlPlane) DeleteCloudToken(_ context.Context, provider string) error {
	delete(f.prov.tokens, provider)
	return nil
}

func (f *fakeControlPlane) CloudOptions(_ context.Context, provider string) (cloud.Options, error) {
	if f.prov.tokens[provider] == "" {
		return cloud.Options{}, controlplane.ErrNotFound
	}
	return cloud.Options{Regions: []cloud.Region{{ID: "fsn1", Name: "Falkenstein"}},
		Sizes: []cloud.Size{{ID: "cx22", CPUs: 2, MemoryMB: 4096, Monthly: 4.51, Currency: "EUR", Regions: []string{"fsn1"}}}}, nil
}

func (f *fakeControlPlane) CloudServers(context.Context) ([]state.CloudServer, error) {
	return nil, nil
}

func (f *fakeControlPlane) CreateCloudServer(_ context.Context, req controlplane.CreateCloudServerRequest) (state.CloudServer, error) {
	f.prov.created = req
	return state.CloudServer{ID: "cs_1", Provider: req.Provider, Name: req.Name, Status: state.CloudBooting}, nil
}

func (f *fakeControlPlane) RemoveCloudServer(_ context.Context, id string) error {
	f.prov.removed = append(f.prov.removed, id)
	return nil
}

func (f *fakeControlPlane) DNSStatus(context.Context) (controlplane.DNSStatus, error) {
	return controlplane.DNSStatus{Configured: f.prov.dnsToken != ""}, nil
}

func (f *fakeControlPlane) SaveDNSToken(_ context.Context, token string) (controlplane.DNSStatus, error) {
	f.prov.dnsToken = token
	return controlplane.DNSStatus{Configured: true}, nil
}

func (f *fakeControlPlane) CheckDNS(ctx context.Context) (controlplane.DNSStatus, error) {
	return f.DNSStatus(ctx)
}

func (f *fakeControlPlane) DeleteDNSToken(context.Context) error {
	f.prov.dnsToken = ""
	return nil
}

func (f *fakeControlPlane) Wildcards(context.Context) ([]state.WildcardCert, error) {
	out := []state.WildcardCert{}
	for _, n := range f.prov.certs {
		out = append(out, state.WildcardCert{Name: n, Status: "pending"})
	}
	return out, nil
}

func (f *fakeControlPlane) AddWildcard(_ context.Context, name string) (state.WildcardCert, error) {
	f.prov.certs = append(f.prov.certs, name)
	return state.WildcardCert{Name: name, Status: "pending"}, nil
}

func (f *fakeControlPlane) RemoveWildcard(_ context.Context, name string) error {
	if len(f.prov.certs) == 0 || f.prov.certs[0] != name {
		return controlplane.ErrNotFound
	}
	f.prov.certs = f.prov.certs[1:]
	return nil
}

func (f *fakeControlPlane) RenewWildcard(_ context.Context, name string) error {
	f.prov.renewed = name
	return nil
}

func TestProvisioningRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodPut, "/api/v1/cloud/providers/hetzner/token", `{"token":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad token: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/cloud/providers/hetzner/token", `{"token":"htok"}`); rec.Code != http.StatusNoContent || f.prov.tokens["hetzner"] != "htok" {
		t.Fatalf("set token: %d %s", rec.Code, rec.Body)
	}
	rec := serve(t, f, http.MethodGet, "/api/v1/cloud", "")
	var got struct {
		Providers []CloudProvider     `json:"providers"`
		Servers   []state.CloudServer `json:"servers"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Providers) != 2 ||
		!got.Providers[0].Configured || got.Providers[1].Configured || got.Servers == nil {
		t.Fatalf("cloud: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/cloud/providers/hetzner/options", ""); rec.Code != http.StatusOK {
		t.Fatalf("options: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/cloud/providers/digitalocean/options", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("options without a token: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, f, http.MethodPost, "/api/v1/cloud/servers", `{"provider":"hetzner","name":"web-1","region":"fsn1","size":"cx22"}`)
	if rec.Code != http.StatusCreated || f.prov.created.Name != "web-1" {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/cloud/servers/cs_1", ""); rec.Code != http.StatusNoContent || f.prov.removed[0] != "cs_1" {
		t.Fatalf("remove: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/nodes/node-1?keep=true", ""); rec.Code != http.StatusNoContent || len(f.prov.detached) != 1 {
		t.Fatalf("detach: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/cloud/providers/hetzner/token", ""); rec.Code != http.StatusNoContent || len(f.prov.tokens) != 0 {
		t.Fatalf("delete token: %d", rec.Code)
	}

	if rec := serve(t, f, http.MethodPut, "/api/v1/projects/shop/domains/shop.example.com", `{"proxied":true}`); rec.Code != http.StatusNoContent || f.prov.proxied != "shop.example.com=on,-" {
		t.Fatalf("proxied: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/projects/shop/domains/shop.example.com", `{"no_cache":false}`); rec.Code != http.StatusNoContent || f.prov.proxied != "shop.example.com=-,off" {
		t.Fatalf("no_cache: %d %s", rec.Code, f.prov.proxied)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/shop/domains/shop.example.com/clear-cache", ""); rec.Code != http.StatusNoContent || f.prov.cleared != "shop.example.com" {
		t.Fatalf("clear cache: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/dns", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"project":"shop"`) {
		t.Fatalf("project dns: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/nodes/n1/tunnel", `{"account_id":"a1"}`); rec.Code != http.StatusOK || f.prov.tunnel != "n1@a1" || !strings.Contains(rec.Body.String(), `"state":"starting"`) {
		t.Fatalf("tunnel: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/nodes/n1/tunnel", ""); rec.Code != http.StatusNoContent || f.prov.tunnel != "" {
		t.Fatalf("tunnel off: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/dns", `{"token":"cftok"}`); rec.Code != http.StatusOK || f.prov.dnsToken != "cftok" {
		t.Fatalf("dns: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/dns", ""); rec.Code != http.StatusOK {
		t.Fatalf("dns status: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/dns/check", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":true`) {
		t.Fatalf("looking again: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/dns", ""); rec.Code != http.StatusNoContent || f.prov.dnsToken != "" {
		t.Fatalf("dns delete: %d", rec.Code)
	}

	if rec := serve(t, f, http.MethodPost, "/api/v1/certificates", `{"name":"*.apps.example.com"}`); rec.Code != http.StatusCreated {
		t.Fatalf("add cert: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/certificates", ""); rec.Code != http.StatusOK {
		t.Fatalf("list certs: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/certificates/*.apps.example.com/renew", ""); rec.Code != http.StatusAccepted || f.prov.renewed != "*.apps.example.com" {
		t.Fatalf("renew: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodDelete, "/api/v1/certificates/%2A.apps.example.com", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove cert: %d %s", rec.Code, rec.Body)
	}
}
