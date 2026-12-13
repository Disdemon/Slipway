package certs

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDNS records the TXT records set, and whether they were removed.
type fakeDNS struct {
	mu  sync.Mutex
	txt map[string]string
}

func (d *fakeDNS) SetTXT(_ context.Context, fqdn, value string) (func(context.Context) error, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.txt[fqdn] = value
	return func(context.Context) error {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.txt, fqdn)
		return nil
	}, nil
}

// fakeCA is just enough of an ACME server (RFC 8555) for one order with
// DNS challenges: it checks a challenge's TXT record is set when the client
// accepts it, and signs the CSR with its own CA.
type fakeCA struct {
	t      *testing.T
	srv    *httptest.Server
	dns    *fakeDNS
	caKey  *ecdsa.PrivateKey
	caCert *x509.Certificate
	mu     sync.Mutex
	names  []string
	valid  map[string]bool // identifier → challenge accepted
	cert   []byte
	nonce  int
}

func newFakeCA(t *testing.T, dns *fakeDNS) *fakeCA {
	ca := &fakeCA{t: t, dns: dns, valid: map[string]bool{}}
	ca.caKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Fake CA"}, IsCA: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &ca.caKey.PublicKey, ca.caKey)
	ca.caCert, _ = x509.ParseCertificate(der)
	ca.srv = httptest.NewServer(http.HandlerFunc(ca.serve))
	t.Cleanup(ca.srv.Close)
	return ca
}

// payload reads a JWS request's payload.
func payload(r *http.Request) []byte {
	var jws struct {
		Payload string `json:"payload"`
	}
	_ = json.NewDecoder(r.Body).Decode(&jws)
	raw, _ := base64.RawURLEncoding.DecodeString(jws.Payload)
	return raw
}

func (ca *fakeCA) serve(w http.ResponseWriter, r *http.Request) {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	u := ca.srv.URL
	ca.nonce++
	w.Header().Set("Replay-Nonce", fmt.Sprintf("nonce-%d", ca.nonce))
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	authz := func(name string) map[string]any {
		status := "pending"
		if ca.valid[name] {
			status = "valid"
		}
		return map[string]any{"status": status, "identifier": map[string]string{"type": "dns", "value": strings.TrimPrefix(name, "*.")},
			"wildcard": strings.HasPrefix(name, "*."), "challenges": []any{
				map[string]any{"type": "http-01", "url": u + "/chal/http/" + name, "token": "h", "status": "pending"},
				map[string]any{"type": "dns-01", "url": u + "/chal/dns/" + name, "token": "tok-" + name, "status": status},
			}}
	}
	order := func() map[string]any {
		var authzs []string
		ready := true
		for _, n := range ca.names {
			authzs = append(authzs, u+"/authz/"+n)
			ready = ready && ca.valid[n]
		}
		o := map[string]any{"status": "pending", "authorizations": authzs, "finalize": u + "/finalize"}
		switch {
		case ca.cert != nil:
			o["status"], o["certificate"] = "valid", u+"/cert"
		case ready:
			o["status"] = "ready"
		}
		return o
	}
	switch p := r.URL.Path; {
	case p == "/dir":
		reply(200, map[string]string{"newNonce": u + "/nonce", "newAccount": u + "/account", "newOrder": u + "/order"})
	case p == "/nonce":
		w.WriteHeader(200)
	case p == "/account":
		w.Header().Set("Location", u+"/acct/1")
		reply(201, map[string]any{"status": "valid"})
	case p == "/order":
		var req struct {
			Identifiers []struct{ Value string } `json:"identifiers"`
		}
		_ = json.Unmarshal(payload(r), &req)
		for _, id := range req.Identifiers {
			ca.names = append(ca.names, id.Value)
		}
		w.Header().Set("Location", u+"/order/1")
		reply(201, order())
	case p == "/order/1":
		reply(200, order())
	case strings.HasPrefix(p, "/authz/"):
		reply(200, authz(strings.TrimPrefix(p, "/authz/")))
	case strings.HasPrefix(p, "/chal/dns/"):
		name := strings.TrimPrefix(p, "/chal/dns/")
		if ca.dns.txt[ChallengeName(name)] == "" {
			reply(400, map[string]string{"type": "urn:ietf:params:acme:error:unauthorized", "detail": "no TXT record at " + ChallengeName(name)})
			return
		}
		ca.valid[name] = true
		reply(200, map[string]any{"type": "dns-01", "url": u + p, "token": "tok-" + name, "status": "valid"})
	case p == "/finalize":
		var req struct {
			CSR string `json:"csr"`
		}
		_ = json.Unmarshal(payload(r), &req)
		der, _ := base64.RawURLEncoding.DecodeString(req.CSR)
		csr, err := x509.ParseCertificateRequest(der)
		if err != nil {
			reply(400, map[string]string{"type": "urn:ietf:params:acme:error:badCSR", "detail": err.Error()})
			return
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: csr.Subject, DNSNames: csr.DNSNames,
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour)}
		ca.cert, _ = x509.CreateCertificate(rand.Reader, tmpl, ca.caCert, csr.PublicKey, ca.caKey)
		w.Header().Set("Location", u+"/order/1")
		reply(200, order())
	case p == "/cert":
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		_, _ = w.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert}))
		_, _ = w.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.caCert.Raw}))
	default:
		_, _ = io.Copy(io.Discard, r.Body)
		reply(404, map[string]string{"type": "urn:ietf:params:acme:error:malformed", "detail": "no such resource " + p})
	}
}

func TestIssue(t *testing.T) {
	dns := &fakeDNS{txt: map[string]string{}}
	ca := newFakeCA(t, dns)
	keyPEM, err := NewAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseKey(keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	var waited []string
	iss := &Issuer{Directory: ca.srv.URL + "/dir", Key: key, Email: "ops@example.com", DNS: dns,
		Propagated: func(_ context.Context, fqdn, value string) error {
			waited = append(waited, fqdn)
			if dns.txt[fqdn] != value {
				t.Errorf("waited for %s before it was set", fqdn)
			}
			return nil
		}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := iss.Issue(ctx, []string{"*.apps.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(waited) != 1 || waited[0] != "_acme-challenge.apps.example.com" {
		t.Fatalf("challenges %v", waited)
	}
	if len(dns.txt) != 0 {
		t.Fatalf("challenge records left behind: %v", dns.txt)
	}
	if strings.Count(string(c.CertPEM), "BEGIN CERTIFICATE") != 2 || !strings.Contains(string(c.KeyPEM), "EC PRIVATE KEY") {
		t.Fatalf("bundle:\n%s", c.CertPEM)
	}
	exp, err := Expiry(c.CertPEM)
	if err != nil || !exp.Equal(c.NotAfter) || time.Until(exp) < 80*24*time.Hour {
		t.Fatalf("expiry %v %v %v", exp, c.NotAfter, err)
	}
	b, _ := pem.Decode(c.CertPEM)
	leaf, _ := x509.ParseCertificate(b.Bytes)
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "*.apps.example.com" {
		t.Fatalf("names %v", leaf.DNSNames)
	}

	// A DNS provider that fails stops the order.
	iss.DNS = failingDNS{}
	ca.names, ca.valid, ca.cert = nil, map[string]bool{}, nil
	if _, err := iss.Issue(ctx, []string{"*.other.example.com"}); err == nil || !strings.Contains(err.Error(), "_acme-challenge.other.example.com") {
		t.Fatalf("failing DNS: %v", err)
	}
}

type failingDNS struct{}

func (failingDNS) SetTXT(context.Context, string, string) (func(context.Context) error, error) {
	return nil, fmt.Errorf("zone not found")
}

func TestNames(t *testing.T) {
	for _, c := range []struct {
		wildcard, host string
		want           bool
	}{
		{"*.apps.example.com", "web.apps.example.com", true},
		{"*.apps.example.com", "WEB.apps.example.com", true},
		{"*.apps.example.com", "a.b.apps.example.com", false},
		{"*.apps.example.com", "apps.example.com", false},
		{"*.apps.example.com", "web.example.com", false},
	} {
		if got := Covers(c.wildcard, c.host); got != c.want {
			t.Errorf("Covers(%s, %s) = %v", c.wildcard, c.host, got)
		}
	}
	for _, ok := range []string{"*.apps.example.com", "*.example.com"} {
		if err := ValidWildcard(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"apps.example.com", "*.com", "*.*.example.com", "*.Example.com", "*.-a.example.com", "*."} {
		if ValidWildcard(bad) == nil {
			t.Errorf("%q is valid", bad)
		}
	}
	if ChallengeName("*.apps.example.com") != "_acme-challenge.apps.example.com" {
		t.Fatal("challenge name")
	}
}
