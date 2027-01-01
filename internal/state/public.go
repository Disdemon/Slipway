package state

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Public access to a database: a TCP port DokForge picks on the database's
// server, an optional list of networks that may connect, and the database's
// own TLS with a certificate DokForge makes. See
// docs/adr/0036-public-databases.md.

// PublicAccess is a database's public port.
type PublicAccess struct {
	// Port is the TCP port on the database's server; it stays the same
	// while public access is on, even when the database moves.
	Port int `json:"port"`
	// Allow lists the IPv4 networks that may connect, such as
	// 203.0.113.7/32; empty lets any address connect.
	Allow []string `json:"allow,omitempty"`
	// Host is the address of the database's server that other servers of
	// the mesh reach it at, empty until it has one.
	Host string `json:"host,omitempty"`
	// Cert is the PEM certificate the database's TLS uses: self-signed, so
	// clients can verify the server with it.
	Cert string `json:"cert"`
	// URL is how to connect from outside, with the password left as
	// PASSWORD, the value of the secret PasswordSecret names; empty while
	// Host is.
	URL            string `json:"url,omitempty"`
	PasswordSecret string `json:"password_secret,omitempty"`
	// key is its PEM private key, sealed at rest.
	key string
}

// The range public ports are picked from.
const (
	PublicPortMin = 20000
	PublicPortMax = 29999
)

// maxAllow bounds a database's allowlist; each entry is a firewall rule.
const maxAllow = 32

// Variables a public database's container gets its certificate in.
const (
	VarTLSCert = "DOKFORGE_TLS_CERT"
	VarTLSKey  = "DOKFORGE_TLS_KEY"
)

// tlsFiles writes the certificate and key from the environment to files
// owner can read, when they are there, for the engine's TLS options.
const tlsFiles = `if [ -n "$DOKFORGE_TLS_CERT" ]; then
  (umask 077
  printf '%s\n' "$DOKFORGE_TLS_CERT" > /tmp/dokforge-tls.crt
  printf '%s\n' "$DOKFORGE_TLS_KEY" > /tmp/dokforge-tls.key
  cat /tmp/dokforge-tls.crt /tmp/dokforge-tls.key > /tmp/dokforge-tls.pem
  chown %OWNER%:%OWNER% /tmp/dokforge-tls.crt /tmp/dokforge-tls.key /tmp/dokforge-tls.pem)
fi
`

// ParseAllow checks an allowlist and returns it in a standard form: IPv4
// networks, an address alone being its /32, sorted, without repeats.
func ParseAllow(in []string) ([]string, error) {
	var prefixes []netip.Prefix
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		var p netip.Prefix
		var err error
		if strings.Contains(s, "/") {
			p, err = netip.ParsePrefix(s)
		} else {
			var a netip.Addr
			if a, err = netip.ParseAddr(s); err == nil {
				p = netip.PrefixFrom(a, a.BitLen())
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%q is not an IP address or network such as 203.0.113.7 or 198.51.100.0/24", s)
		}
		if !p.Addr().Unmap().Is4() {
			return nil, fmt.Errorf("%s: only IPv4 addresses can be allowed; the public port listens on IPv4", s)
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), min(p.Bits(), 32)).Masked()
		if p.Bits() == 0 {
			return nil, fmt.Errorf("%s allows every address; leave the allowlist empty instead", s)
		}
		prefixes = append(prefixes, p)
	}
	slices.SortFunc(prefixes, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	prefixes = slices.Compact(prefixes)
	var out []string
	for _, p := range prefixes {
		out = append(out, p.String())
	}
	if len(out) > maxAllow {
		return nil, fmt.Errorf("at most %d addresses or networks can be allowed", maxAllow)
	}
	return out, nil
}

// PublicContainerPort is the port inside the container the public port
// leads to: one that offers TLS.
func (d Database) PublicContainerPort() int {
	if p := engines[d.Engine].tlsPort; p != 0 {
		return p
	}
	return d.Port()
}

// tlsCommand is the database's command with its TLS on, from the
// certificate in VarTLSCert and VarTLSKey.
func (d Database) tlsCommand() []string {
	e := engines[d.Engine]
	return []string{"sh", "-c", strings.ReplaceAll(tlsFiles, "%OWNER%", e.tlsOwner) + e.tlsStart}
}

// PublicURL is how to connect to the database from outside, with the
// password left as PASSWORD; empty while its server's address is unknown.
func (svc Service) PublicURL() string {
	p, d := svc.Public, svc.Database
	if p == nil || d == nil || p.Host == "" {
		return ""
	}
	addr := net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
	env := svc.Spec.Env
	get := func(k, def string) string {
		if v := env[k]; v != "" && !strings.Contains(v, "${{") {
			return v
		}
		return def
	}
	switch d.Engine {
	case EnginePostgres:
		return fmt.Sprintf("postgresql://%s:PASSWORD@%s/%s?sslmode=require", get("POSTGRES_USER", "app"), addr, get("POSTGRES_DB", "app"))
	case EngineMySQL:
		return fmt.Sprintf("mysql://%s:PASSWORD@%s/%s?ssl-mode=REQUIRED", get("MYSQL_USER", "app"), addr, get("MYSQL_DATABASE", "app"))
	case EngineMariaDB:
		return fmt.Sprintf("mysql://%s:PASSWORD@%s/%s?ssl-mode=REQUIRED", get("MARIADB_USER", "app"), addr, get("MARIADB_DATABASE", "app"))
	case EngineMongoDB:
		// directConnection: the replica set names its one member by its
		// private name, which only the environment resolves.
		return fmt.Sprintf("mongodb://%s:PASSWORD@%s/%s?authSource=admin&directConnection=true&tls=true&tlsAllowInvalidHostnames=true",
			get("MONGO_INITDB_ROOT_USERNAME", "app"), addr, get("MONGO_INITDB_DATABASE", "app"))
	case EngineRedis:
		return fmt.Sprintf("rediss://default:PASSWORD@%s", addr)
	}
	return ""
}

// PasswordSecret names the secret holding the password PublicURL leaves
// out.
func (d Database) PasswordSecret() string {
	if s := engines[d.Engine].secrets; len(s) > 0 {
		return s[0]
	}
	return ""
}

// withPublic adds a public database's port, certificate and TLS command to
// the workload it runs as.
func (svc Service) withPublic(w workload.Spec) workload.Spec {
	p, d := svc.Public, svc.Database
	if p == nil || d == nil || p.key == "" {
		return w
	}
	// Only IPv4: the allowlist is enforced by iptables.
	w.Ports = append(slices.Clone(w.Ports), workload.Port{
		HostPort: p.Port, ContainerPort: d.PublicContainerPort(), Protocol: "tcp", HostIP: "0.0.0.0",
	})
	env := make(map[string]string, len(w.Env)+2)
	for k, v := range w.Env {
		env[k] = v
	}
	env[VarTLSCert] = p.Cert
	env[VarTLSKey] = p.key
	w.Env = env
	w.Command = d.tlsCommand()
	return w
}

// newDatabaseCert makes a self-signed certificate for a database's TLS,
// good for ten years. Clients that check it trust it as its own CA.
func newDatabaseCert(name string, now time.Time) (certPEM, keyPEM string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return "", "", err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name, Organization: []string{"DokForge"}},
		DNSNames:              []string{name},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return "", "", err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})), nil
}

// SetPublicAccess turns a database's public port on, with the networks
// allowed to connect, or off when on is false. Turning it on picks a port
// the first time; changing the allowlist keeps it. The database is
// restarted with its TLS on, or off.
func (s *PostgresStore) SetPublicAccess(ctx context.Context, project, env, name string, on bool, allow []string, now time.Time) (Service, Change, error) {
	allow, err := ParseAllow(allow)
	if err != nil {
		return Service{}, Change{}, kindError(ErrInvalid, err)
	}
	if !on && len(allow) > 0 {
		return Service{}, Change{}, kindError(ErrInvalid, errors.New("an allowlist needs public access on"))
	}
	env = environmentName(env)
	var svc Service
	var change Change
	err = s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if cur.Database == nil {
			return kindError(ErrInvalid, fmt.Errorf("%s is not a database; only databases get a public port, other services publish host ports", cur.Label()))
		}
		if cur.Database.KeepsFiles() {
			return kindError(ErrInvalid, fmt.Errorf("%s keeps files over HTTP; give it a domain instead of a public port", cur.Label()))
		}
		if cur.Preview {
			return kindError(ErrInvalid, errors.New("a preview's databases cannot be public"))
		}
		if err := notUpgrading(cur); err != nil {
			return err
		}
		if on && cur.Failover.Active() {
			return errNotAlone(cur, "a public port")
		}
		if !on {
			if cur.Public == nil {
				svc = cur
				return nil
			}
			if _, err := tx.Exec(ctx, "UPDATE services SET public_port = NULL, public_allow = '{}', updated_at = $2 WHERE id = $1", cur.ID, now); err != nil {
				return err
			}
			cur.Public = nil
			change.Nodes = appendPlacementNodes(change.Nodes, cur)
			svc, err = s.getService(ctx, tx, project, env, name, false)
			return err
		}
		pub := cur.Public
		if pub == nil {
			pub = &PublicAccess{}
			// The certificate is kept when public access is turned off, so
			// clients that trust it keep working when it is on again.
			var cert, key string
			if err := tx.QueryRow(ctx, "SELECT public_cert, public_key FROM services WHERE id = $1", cur.ID).Scan(&cert, &key); err != nil {
				return err
			}
			if cert == "" {
				if cert, key, err = newDatabaseCert(cur.Name+"."+MeshDomain(cur.Project, cur.Environment), now); err != nil {
					return err
				}
				if key, err = s.keys.sealString(projectScope(cur.projectID), labelPublicKey, key); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, "UPDATE services SET public_cert = $2, public_key = $3 WHERE id = $1", cur.ID, cert, key); err != nil {
					return err
				}
			}
			if pub.key, err = s.keys.openString(projectScope(cur.projectID), labelPublicKey, key); err != nil {
				return err
			}
			pub.Cert = cert
			if pub.Port, err = s.freePublicPort(ctx, tx, cur); err != nil {
				return err
			}
		}
		pub.Allow = allow
		cur.Public = pub
		if cur.NodeID != "" {
			if err := s.fits(ctx, tx, cur); err != nil {
				return kindError(ErrConflict, err)
			}
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET public_port = $2, public_allow = $3, updated_at = $4 WHERE id = $1",
			cur.ID, pub.Port, allowOrEmpty(pub.Allow), now); err != nil {
			return err
		}
		change.Nodes = appendPlacementNodes(change.Nodes, cur)
		// Read again for its server's address and URL.
		svc, err = s.getService(ctx, tx, project, env, name, false)
		return err
	})
	if err != nil {
		return Service{}, Change{}, err
	}
	return svc, change, nil
}

func allowOrEmpty(a []string) []string {
	if a == nil {
		return []string{}
	}
	return a
}

func appendPlacementNodes(nodes []string, svc Service) []string {
	for _, p := range svc.Placements() {
		nodes = appendNode(nodes, p.NodeID)
	}
	return nodes
}

// freePublicPort picks the lowest port in the range that no database has
// and nothing on the database's server binds.
func (s *PostgresStore) freePublicPort(ctx context.Context, tx pgx.Tx, svc Service) (int, error) {
	rows, err := tx.Query(ctx, "SELECT public_port FROM services WHERE public_port IS NOT NULL")
	if err != nil {
		return 0, err
	}
	taken, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return 0, err
	}
	used := map[int]bool{}
	for _, p := range taken {
		used[p] = true
	}
	if svc.NodeID != "" {
		placed, err := s.placedOn(ctx, tx, svc.NodeID)
		if err != nil {
			return 0, err
		}
		for _, o := range placed {
			for _, p := range checkWorkload(o).Ports {
				used[p.HostPort] = true
			}
		}
	}
	for p := PublicPortMin; p <= PublicPortMax; p++ {
		if !used[p] {
			return p, nil
		}
	}
	return 0, kindError(ErrConflict, fmt.Errorf("every public port from %d to %d is taken", PublicPortMin, PublicPortMax))
}

// openPublic fills in a scanned service's public access.
func (s *PostgresStore) openPublic(svc *Service, port *int, allow []string, cert, key, endpoint string) error {
	if port == nil {
		return nil
	}
	k, err := s.keys.openString(projectScope(svc.projectID), labelPublicKey, key)
	if err != nil {
		return err
	}
	host := ""
	if h, _, err := net.SplitHostPort(endpoint); err == nil {
		host = h
	}
	if len(allow) == 0 {
		allow = nil
	}
	svc.Public = &PublicAccess{Port: *port, Allow: allow, Host: host, Cert: cert, key: k}
	svc.Public.URL = svc.PublicURL()
	if svc.Database != nil {
		svc.Public.PasswordSecret = svc.Database.PasswordSecret()
	}
	return nil
}
