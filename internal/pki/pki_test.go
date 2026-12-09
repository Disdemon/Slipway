package pki

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func TestLoadOrCreateCAPersists(t *testing.T) {
	dir := t.TempDir()
	first, err := LoadOrCreateCA(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateCA(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if first.Fingerprint() != second.Fingerprint() {
		t.Fatal("reloading created a different CA")
	}
}

func TestLoadOrCreateCARefusesHalfAPair(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreateCA(dir, now); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, caKeyFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateCA(dir, now); err == nil || !strings.Contains(err.Error(), "only one of") {
		t.Fatalf("err = %v, want refusal to replace a CA whose key is missing", err)
	}
}

func TestServerCertUsage(t *testing.T) {
	ca, err := NewCA(now)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.IssueServerCert([]string{"panel.example.com", "10.0.0.5"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.Certificate) != 2 {
		t.Fatalf("chain has %d certificates, want leaf and CA", len(cert.Certificate))
	}
	chain := []*x509.Certificate{cert.Leaf}
	if err := VerifyServer(ca.Cert, chain, now); err != nil {
		t.Fatalf("VerifyServer: %v", err)
	}
	if _, err := VerifyNode(ca.Cert, cert.Leaf, now); err == nil {
		t.Fatal("a server certificate was accepted as a node certificate")
	}
	if err := VerifyServer(ca.Cert, chain, now.Add(ServerCertValidity+time.Hour)); err == nil {
		t.Fatal("an expired server certificate was accepted")
	}
}

func TestSignNodeCSR(t *testing.T) {
	ca, err := NewCA(now)
	if err != nil {
		t.Fatal(err)
	}
	_, csr, err := NewNodeKey()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignNodeCSR(csr, "node-abc", now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := VerifyNode(ca.Cert, cert, now)
	if err != nil || id != "node-abc" {
		t.Fatalf("VerifyNode = %q, %v; want node-abc", id, err)
	}
	if err := VerifyServer(ca.Cert, []*x509.Certificate{cert}, now); err == nil {
		t.Fatal("a node certificate was accepted as a server certificate")
	}

	other, err := NewCA(now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyNode(other.Cert, cert, now); err == nil {
		t.Fatal("a node certificate was accepted by another cluster's CA")
	}
}

func TestSignNodeCSRRejectsBadSignature(t *testing.T) {
	ca, err := NewCA(now)
	if err != nil {
		t.Fatal(err)
	}
	_, csr, err := NewNodeKey()
	if err != nil {
		t.Fatal(err)
	}
	csr[len(csr)-1] ^= 0xff
	if _, err := ca.SignNodeCSR(csr, "node-abc", now); err == nil {
		t.Fatal("a CSR with a broken signature was signed")
	}
}

func TestFindCA(t *testing.T) {
	ca, err := NewCA(now)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.IssueServerCert([]string{"localhost"}, now)
	if err != nil {
		t.Fatal(err)
	}
	chain := []*x509.Certificate{cert.Leaf, ca.Cert}
	if got, err := FindCA(chain, ca.Fingerprint()); err != nil || got != ca.Cert {
		t.Fatalf("FindCA = %v, %v", got, err)
	}
	// The leaf's own fingerprint must not count: it is not a CA.
	if _, err := FindCA(chain, Fingerprint(cert.Leaf)); err == nil {
		t.Fatal("FindCA matched a non-CA certificate")
	}
}
