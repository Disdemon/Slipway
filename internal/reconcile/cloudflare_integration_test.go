package reconcile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestVisitorsThroughCloudflareAgainstRealDocker sends requests through a
// real Caddy as Cloudflare's proxy and a tunnel would, and as somebody who
// only pretends to be them. Nothing is sent to Cloudflare. It runs when
// DOKFORGE_DOCKER_TESTS=1.
func TestVisitorsThroughCloudflareAgainstRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	b := make([]byte, 4)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	nodeID, network, app := "test-"+suffix, "dokforge-test-"+suffix, "cf-"+suffix
	dir := t.TempDir()
	t.Cleanup(func() {
		bg := context.Background()
		for _, label := range []string{LabelNode, LabelProxy, LabelTunnel} {
			cs, _ := client.ListContainers(bg, map[string]string{label: nodeID})
			for _, c := range cs {
				_ = client.RemoveContainer(bg, c.ID)
			}
		}
		_ = client.RemoveNetwork(bg, network)
		_ = client.RemoveNetwork(bg, tunnelNetwork)
	})

	// Every container here is at Cloudflare, as far as the proxy knows.
	ranges := proxy.CloudflareRanges
	proxy.CloudflareRanges = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}
	t.Cleanup(func() { proxy.CloudflareRanges = ranges })

	spec := workload.Spec{Name: app, Image: "busybox:1.37", Command: []string{"sh", "-c",
		`mkdir -p /www/cgi-bin && printf '#!/bin/sh\nprintf "Content-Type: text/plain\\r\\n\\r\\n"\necho "for=$HTTP_X_FORWARDED_FOR proto=$HTTP_X_FORWARDED_PROTO"\n' > /www/cgi-bin/who && chmod +x /www/cgi-bin/who && exec httpd -f -p 8080 -h /www`}}
	const visitor = "198.51.100.7"
	proxied, direct, down := "proxied-"+app+".localhost", "direct-"+app+".localhost", "down-"+app+".localhost"
	open, shut := "open-"+app+".example.com", "shut-"+app+".example.com"
	route := func(domain string) *agentv1.Route { return &agentv1.Route{Domain: domain, Workload: app, Port: 8080} }
	routes := []*agentv1.Route{route(proxied), route(direct), route(down), route(open), route(shut)}
	routes[0].Proxied, routes[0].NoCache = true, true
	routes[2].Proxied = true
	routes[2].Maintenance = &agentv1.Maintenance{Allow: []string{visitor}}
	routes[4].Maintenance = &agentv1.Maintenance{Allow: []string{visitor}}
	desired := Desired{Known: true, Generation: 1, HTTPLogs: true, Workloads: []workload.Spec{spec}, Routes: routes,
		// No certificate authority hears of these two.
		NoCertificates: []string{open, shut},
		// Not a token: cloudflared stops before it connects to anything.
		Tunnel: &agentv1.Tunnel{Id: "test", Token: "not-a-token"}}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	w := &Workloads{Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Network: network, Log: log, StopTimeout: time.Second, PullTimeout: 2 * time.Minute}
	p := &Proxy{Runtime: client, NodeID: nodeID, Desired: func() Desired { return desired },
		Dir: dir, Name: "dokforge-proxy-" + suffix, Volume: "dokforge-proxy-test-" + suffix, Network: network,
		HTTPPort: freePort(t), HTTPSPort: freePort(t), Serving: w.Serving, Log: log, PullTimeout: 2 * time.Minute}
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		if err := errors.Join(w.Reconcile(ctx), p.Reconcile(ctx)); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		cs, err := client.ListContainers(ctx, map[string]string{LabelTunnel: nodeID})
		if err != nil {
			t.Fatal(err)
		}
		if len(cs) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the tunnel's container was never made")
		}
	}

	cs, err := client.ListContainers(ctx, map[string]string{LabelProxy: nodeID})
	if err != nil || len(cs) != 1 {
		t.Fatalf("the proxy container: %v, %v", cs, err)
	}
	d, err := client.InspectContainer(ctx, cs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	// ask makes a request from a new container on a network of the proxy's.
	ask := func(from, url, host string, headers ...string) string {
		t.Helper()
		args := []string{"run", "--rm", "--network", from, "--add-host", host + ":" + d.IP(from), "--entrypoint", "wget", DefaultProxyImage,
			"-S", "-O-", "--no-check-certificate"}
		for _, h := range headers {
			args = append(args, "--header", h)
		}
		var out []byte
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
			out, err = exec.CommandContext(ctx, "docker", append(args, url)...).CombinedOutput()
			// Any answer will do once the app and its certificate are there.
			if s := string(out); strings.Contains(s, "HTTP/1.1 ") && !strings.Contains(s, "HTTP/1.1 404") && !strings.Contains(s, "HTTP/1.1 502") {
				return s
			}
		}
		t.Fatalf("%s %v: %v: %s", url, headers, err, out)
		return ""
	}
	says := "Cf-Connecting-Ip: " + visitor
	tunnelled := func(from, host string, headers ...string) string {
		t.Helper()
		return ask(from, "http://"+host+":8088/cgi-bin/who", host, append(headers, "Host: "+host)...)
	}
	for _, tc := range []struct {
		name, got string
		has, not  string
	}{
		{"through the proxy", ask(network, "https://"+proxied+"/cgi-bin/who", proxied, says), "for=" + visitor + " proto=https", ""},
		{"a domain that is not proxied", ask(network, "https://"+direct+"/cgi-bin/who", direct, says), "proto=https", visitor},
		{"an allowlist, with a header", ask(network, "https://"+down+"/cgi-bin/who", down, says), "503", "for="},
		{"nothing is stored", ask(network, "https://"+proxied+"/cgi-bin/who", proxied), "Cdn-Cache-Control: no-store", ""},
		{"through the tunnel", tunnelled(tunnelNetwork, open, says), "for=" + visitor + " proto=https", ""},
		{"an allowlist, through the tunnel", tunnelled(tunnelNetwork, shut, says), "for=" + visitor, "503"},
		{"another visitor, through the tunnel", tunnelled(tunnelNetwork, shut, "Cf-Connecting-Ip: 192.0.2.1"), "503", "for="},
		{"nobody named, through the tunnel", tunnelled(tunnelNetwork, shut), "503", "for="},
		{"an app on the tunnel's port", tunnelled(network, shut, says), "503", "for="},
		{"an app on it, an open domain", tunnelled(network, open, says), "proto=https", visitor},
	} {
		if !strings.Contains(strings.ToLower(tc.got), strings.ToLower(tc.has)) || tc.not != "" && strings.Contains(tc.got, tc.not) {
			t.Errorf("%s: want %q and not %q in:\n%s", tc.name, tc.has, tc.not, tc.got)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, AccessLogFile)); err != nil || !strings.Contains(string(raw), `"visitor":"`+visitor+`"`) {
		t.Errorf("the request log: %v: %s", err, raw)
	}
}
