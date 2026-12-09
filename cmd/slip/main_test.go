package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/workload"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"no args", nil, 2, "", "Usage:"},
		{"version", []string{"version"}, 0, "slip dev", ""},
		{"help", []string{"help"}, 0, "Commands:", ""},
		{"unknown", []string{"deploy-the-moon"}, 2, "", `unknown command "deploy-the-moon"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if !strings.Contains(stdout.String(), tt.wantStdout) {
				t.Errorf("stdout = %q, want it to contain %q", stdout.String(), tt.wantStdout)
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.wantStderr)
			}
		})
	}
}

func TestParsePort(t *testing.T) {
	for in, want := range map[string]workload.Port{
		"8080:80":             {HostPort: 8080, ContainerPort: 80},
		"53:53/udp":           {HostPort: 53, ContainerPort: 53, Protocol: "udp"},
		"127.0.0.1:5432:5432": {HostPort: 5432, ContainerPort: 5432, HostIP: "127.0.0.1"},
		"[::1]:80:8080":       {HostPort: 80, ContainerPort: 8080, HostIP: "::1"},
	} {
		got, err := parsePort(in)
		if err != nil || got != want {
			t.Errorf("parsePort(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"80", "a:b", "1:2:x"} {
		if _, err := parsePort(bad); err == nil {
			t.Errorf("parsePort(%q) accepted", bad)
		}
	}
}

func TestParseVolume(t *testing.T) {
	if v, err := parseVolume("pg:/var/lib/postgresql/data"); err != nil || v.Name != "pg" || v.ReadOnly {
		t.Errorf("got %+v, %v", v, err)
	}
	if v, err := parseVolume("cfg:/etc/app:ro"); err != nil || !v.ReadOnly {
		t.Errorf("got %+v, %v", v, err)
	}
	for _, bad := range []string{"novolume", "a:/b:rw", "a:/b:ro:x"} {
		if _, err := parseVolume(bad); err == nil {
			t.Errorf("parseVolume(%q) accepted", bad)
		}
	}
}

func TestParseBytes(t *testing.T) {
	for in, want := range map[string]int64{"256m": 256 << 20, "1g": 1 << 30, "1G": 1 << 30, "512MB": 512 << 20, "1048576": 1 << 20} {
		if got, err := parseBytes(in); err != nil || got != want {
			t.Errorf("parseBytes(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "b", "m", "-1m", "lots"} {
		if _, err := parseBytes(bad); err == nil {
			t.Errorf("parseBytes(%q) accepted", bad)
		}
	}
}

func TestServiceState(t *testing.T) {
	type status = struct {
		State       string `json:"state"`
		ContainerID string `json:"container_id"`
		Message     string `json:"message"`
		Current     bool   `json:"current"`
	}
	for want, s := range map[string]serviceView{
		"unplaced":     {},
		"pending":      {NodeID: "n1"},
		"running":      {NodeID: "n1", Status: &status{State: "running", Current: true}},
		"updating":     {NodeID: "n1", Status: &status{State: "running"}},
		"deploying #4": {NodeID: "n1", Status: &status{State: "running"}, Deploy: deploySummary{Number: 4, Status: "pending"}},
		"failed":       {NodeID: "n1", Status: &status{State: "failed"}},
	} {
		if got, _, _ := serviceState(s); got != want {
			t.Errorf("serviceState(%+v) = %q, want %q", s, got, want)
		}
	}
}

func TestParseDomain(t *testing.T) {
	for in, want := range map[string]domain{
		"app.example.com":      {Host: "app.example.com"},
		"App.Example.com:8080": {Host: "app.example.com", Port: 8080},
	} {
		if got, err := parseDomain(in); err != nil || got != want {
			t.Errorf("parseDomain(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", ":80", "app.example.com:http", "app.example.com:0", "https://app.example.com"} {
		if _, err := parseDomain(bad); err == nil {
			t.Errorf("parseDomain(%q) accepted", bad)
		}
	}
	if got := formatDomains([]domain{{Host: "a.example.com", Port: 80}, {Host: "b.example.com", Port: 8080}}); got != "a.example.com, b.example.com->8080" {
		t.Errorf("formatDomains = %q", got)
	}
}
