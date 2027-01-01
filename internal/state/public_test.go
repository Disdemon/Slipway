package state

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestParseAllow(t *testing.T) {
	got, err := ParseAllow([]string{" 198.51.100.9/24", "203.0.113.7", "", "198.51.100.0/24", "::ffff:192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"192.0.2.1/32", "198.51.100.0/24", "203.0.113.7/32"}; !slices.Equal(got, want) {
		t.Errorf("allow = %v, want %v", got, want)
	}
	for _, bad := range []string{"2001:db8::/32", "0.0.0.0/0", "example.com", "10.0.0.1/33"} {
		if _, err := ParseAllow([]string{bad}); err == nil {
			t.Errorf("%q allowed", bad)
		}
	}
}

func TestPublicAccess(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.SetNodeMesh(ctx, "n1", "key1", "203.0.113.50:51820", 16); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx", Ports: []workload.Port{{HostPort: PublicPortMin, ContainerPort: 80}}}, "")
	for _, name := range []string{"db", "cache"} {
		engine := map[string]string{"db": EnginePostgres, "cache": EngineRedis}[name]
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name}, ServiceOptions{Database: &Database{Engine: engine}}, t0); err != nil {
			t.Fatal(err)
		}
	}

	if _, _, err := s.SetPublicAccess(ctx, "shop", "", "web", true, nil, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a web service went public: %v", err)
	}
	if _, _, err := s.SetPublicAccess(ctx, "shop", "", "db", true, []string{"2001:db8::1"}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("IPv6 allowed: %v", err)
	}

	db, change, err := s.SetPublicAccess(ctx, "shop", "", "db", true, []string{"203.0.113.7"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	p := db.Public
	// web binds the first port of the range on the same server.
	if p == nil || p.Port != PublicPortMin+1 || !slices.Equal(p.Allow, []string{"203.0.113.7/32"}) || !slices.Contains(change.Nodes, "n1") {
		t.Fatalf("public = %+v, change %v", p, change)
	}
	if p.Host != "203.0.113.50" || !strings.HasPrefix(p.URL, "postgresql://app:PASSWORD@203.0.113.50:20001/app?sslmode=require") || p.PasswordSecret != "POSTGRES_PASSWORD" {
		t.Errorf("host %q url %q secret %q", p.Host, p.URL, p.PasswordSecret)
	}
	block, _ := pem.Decode([]byte(p.Cert))
	if block == nil {
		t.Fatalf("cert %q", p.Cert)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || cert.Subject.CommonName != "db.shop.internal" {
		t.Fatalf("cert %v: %v", cert, err)
	}

	// The workload publishes the port, on IPv4, to Postgres, with TLS.
	w := db.Workload()
	if !slices.Contains(w.Ports, workload.Port{HostPort: PublicPortMin + 1, ContainerPort: 5432, Protocol: "tcp", HostIP: "0.0.0.0"}) {
		t.Errorf("ports %+v", w.Ports)
	}
	if w.Env[VarTLSCert] != p.Cert || !strings.Contains(w.Env[VarTLSKey], "PRIVATE KEY") {
		t.Errorf("certificate not in the environment")
	}
	if len(w.Command) != 3 || !strings.Contains(w.Command[2], "chown postgres:postgres") || !strings.Contains(w.Command[2], "-c ssl=on") {
		t.Errorf("command %q", w.Command)
	}

	// The key is sealed at rest.
	var stored string
	if err := s.pool.QueryRow(ctx, "SELECT public_key FROM services WHERE name = 'db'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "PRIVATE KEY") {
		t.Error("the private key is stored in the clear")
	}

	// Redis takes TLS on its own port; the next database gets the next port.
	cache, _, err := s.SetPublicAccess(ctx, "shop", "", "cache", true, nil, t0)
	if err != nil {
		t.Fatal(err)
	}
	if cache.Public.Port != PublicPortMin+2 || cache.Public.Allow != nil || !strings.HasPrefix(cache.Public.URL, "rediss://default:PASSWORD@") {
		t.Errorf("cache public %+v", cache.Public)
	}
	if w := cache.Workload(); !slices.ContainsFunc(w.Ports, func(p workload.Port) bool { return p.ContainerPort == 6380 }) || !strings.Contains(w.Command[2], "--tls-port 6380") {
		t.Errorf("cache workload %+v %q", w.Ports, w.Command)
	}

	// Changing the allowlist keeps the port.
	db, _, err = s.SetPublicAccess(ctx, "shop", "", "db", true, nil, t0)
	if err != nil || db.Public.Port != p.Port || db.Public.Allow != nil {
		t.Fatalf("allow any: %+v %v", db.Public, err)
	}

	// A copy of the environment gets the database private.
	if _, err := s.CreateEnvironment(ctx, "shop", "staging", "production", t0); err != nil {
		t.Fatal(err)
	}
	copied, err := s.GetService(ctx, "shop", "staging", "db")
	if err != nil || copied.Public != nil {
		t.Errorf("copy public %+v %v", copied.Public, err)
	}

	// Off: the port goes, the certificate stays for next time.
	db, _, err = s.SetPublicAccess(ctx, "shop", "", "db", false, nil, t0)
	if err != nil || db.Public != nil || strings.Contains(strings.Join(db.Workload().Command, " "), "ssl") {
		t.Fatalf("off: %+v %q %v", db.Public, db.Workload().Command, err)
	}
	if _, _, err := s.SetPublicAccess(ctx, "shop", "", "db", false, []string{"203.0.113.7"}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("allowlist with access off: %v", err)
	}
	db, _, err = s.SetPublicAccess(ctx, "shop", "", "db", true, nil, t0)
	if err != nil || db.Public.Cert != p.Cert {
		t.Errorf("on again: new certificate (%v)", err)
	}

	// Another service may not take a public port on the same server.
	_, _, err = s.PutService(ctx, "shop", "", workload.Spec{Name: "api", Image: "nginx", Ports: []workload.Port{{HostPort: db.Public.Port, ContainerPort: 80}}}, ServiceOptions{}, t0)
	if err == nil {
		t.Error("a service took a database's public port")
	}
}
