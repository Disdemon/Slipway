package main

import (
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/cpbackup"
)

func TestRestoreNotes(t *testing.T) {
	m := cpbackup.Manifest{Hostname: "cp1", PublicURL: "https://slip.example.com", AgentAddress: "slip.example.com:7443",
		Nodes: []cpbackup.Node{{ID: "node-1", Hostname: "cp1"}, {ID: "node-2", Hostname: "web2"}, {ID: "node-3", Hostname: "web3"}}}

	same := restoreNotes(m, "https://slip.example.com", "slip.example.com:7443")
	for _, want := range []string{"cp1, shows as offline", "slip nodes remove node-1", "Point slip.example.com at this server",
		"(web2, web3) reconnect", "slip-agent repoint --server slip.example.com:7443"} {
		if !strings.Contains(same, want) {
			t.Errorf("same address: no %q in\n%s", want, same)
		}
	}
	if strings.Contains(same, "dashboard moved") {
		t.Errorf("same address says the dashboard moved:\n%s", same)
	}

	moved := restoreNotes(cpbackup.Manifest{Hostname: "cp1", PublicURL: "https://1-2-3-4.sslip.io", AgentAddress: "1-2-3-4.sslip.io:7443",
		Nodes: m.Nodes}, "https://5-6-7-8.sslip.io", "5-6-7-8.sslip.io:7443")
	for _, want := range []string{"still reach slipd at 1-2-3-4.sslip.io:7443", "repoint --server 5-6-7-8.sslip.io:7443",
		"moved from https://1-2-3-4.sslip.io to https://5-6-7-8.sslip.io"} {
		if !strings.Contains(moved, want) {
			t.Errorf("moved: no %q in\n%s", want, moved)
		}
	}

	if strings.Contains(moved, "also answers") {
		t.Errorf("no domains, yet they are named:\n%s", moved)
	}
	domains := restoreNotes(cpbackup.Manifest{Hostname: "cp1", PublicURL: "https://1-2-3-4.sslip.io", PanelDomains: []string{"panel.example.com", "new.example.com"}},
		"https://new.example.com", "new.example.com:7443")
	if !strings.Contains(domains, "also answers at panel.example.com: point that") {
		t.Errorf("the dashboard's domains:\n%s", domains)
	}

	byIP := restoreNotes(cpbackup.Manifest{Hostname: "cp1", AgentAddress: "10.0.0.1:7443", Nodes: m.Nodes}, "", "10.0.0.1:7443")
	if !strings.Contains(byIP, "still reach slipd at 10.0.0.1:7443") {
		t.Errorf("same IP is a new server: \n%s", byIP)
	}

	alone := restoreNotes(cpbackup.Manifest{Hostname: "cp1", Nodes: m.Nodes[:1]}, "", "x:7443")
	if strings.Contains(alone, "repoint") {
		t.Errorf("one server, yet repoint:\n%s", alone)
	}
}
