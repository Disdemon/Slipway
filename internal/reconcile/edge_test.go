package reconcile

import (
	"encoding/json"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Docker's port proxy reaches Caddy from a network's gateway for visitors
// whose address it hides, so an allowlist never lets a gateway in; with none
// known it lets nobody in.
func TestProxyShutsAllowlistsToGateways(t *testing.T) {
	h := newProxyHarness(t)
	h.desired = Desired{Known: true, Generation: 1, Routes: []*agentv1.Route{
		{Domain: "down.example.com", Workload: "default-web", Port: 8080,
			Maintenance: &agentv1.Maintenance{Allow: []string{"172.16.0.0/12"}}},
	}}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if conf := h.loader.last(); strings.Contains(conf, "172.16.0.0/12") {
		t.Errorf("an allowlist with no gateway known:\n%s", conf)
	}

	h.rt.mu.Lock()
	for _, c := range h.rt.containers {
		if c.Labels[LabelProxy] != "" {
			c.NetworkSettings.Networks = map[string]json.RawMessage{
				DefaultProxyNetwork: json.RawMessage(`{"IPAddress":"172.18.0.2","Gateway":"172.18.0.1","IPv6Gateway":""}`),
				"mesh":              json.RawMessage(`{"Gateway":"10.201.0.1","IPv6Gateway":"fd00::1"}`),
			}
		}
	}
	h.rt.mu.Unlock()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	conf := h.loader.last()
	for _, want := range []string{`"172.16.0.0/12"`, `["10.201.0.1","172.18.0.1","fd00::1"]`} {
		if !strings.Contains(strings.Join(strings.Fields(conf), ""), want) {
			t.Errorf("config lacks %s:\n%s", want, conf)
		}
	}
}

// A maintenance page and redirects need no container; a password alone does
// not make a route of a domain nothing serves.
func TestProxyAnswersAloneWithNothingRunning(t *testing.T) {
	for _, mode := range []string{"aliases", "lookups"} {
		t.Run(mode, func(t *testing.T) {
			h := newProxyHarness(t)
			if mode == "lookups" {
				h.p.Serving = func(string) string { return "" }
			}
			h.desired = Desired{Known: true, Generation: 1, Routes: []*agentv1.Route{
				{Domain: "down.example.com", Workload: "default-web", Port: 8080,
					Maintenance: &agentv1.Maintenance{Title: "Back soon"}},
				{Domain: "moved.example.com", Workload: "default-old", Port: 8080,
					Redirects: []*agentv1.Redirect{{From: "/*", To: "https://example.com/*", Status: 301}}},
				{Domain: "locked.example.com", Workload: "default-api", Port: 8080, Protected: true,
					BasicAuth: []*agentv1.BasicAuthAccount{{Username: "ada", PasswordHash: "$2a$10$hash"}}},
			}}
			if err := h.pass(t); err != nil {
				t.Fatal(err)
			}
			conf := h.loader.last()
			for _, want := range []string{"down.example.com", "Back soon", "moved.example.com", "https://example.com{http.request.uri}"} {
				if !strings.Contains(conf, want) {
					t.Errorf("config lacks %q:\n%s", want, conf)
				}
			}
			// With aliases a route dials a name whether or not a container
			// has it; with lookups there is no route until one serves.
			if got := strings.Contains(conf, "locked.example.com"); got != (mode == "aliases") {
				t.Errorf("the locked domain has a route: %v", got)
			}
			if mode == "aliases" && !strings.Contains(conf, "$2a$10$hash") {
				t.Errorf("no password hash:\n%s", conf)
			}
		})
	}
}
