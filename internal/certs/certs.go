// Package certs gets wildcard certificates from an ACME certificate
// authority, Let's Encrypt by default, answering its DNS challenge with a
// TXT record. slipd issues them and sends them to the servers that serve
// names under them. See docs/adr/0044-cloud-servers-dns-and-wildcards.md.
package certs

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/acme"
)

// LetsEncrypt is Let's Encrypt's production directory.
const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// RenewBefore is how long before it expires a certificate is renewed.
const RenewBefore = 30 * 24 * time.Hour

// DNS sets the TXT records of DNS challenges.
type DNS interface {
	// SetTXT adds a TXT record and returns a function that removes it.
	SetTXT(ctx context.Context, fqdn, value string) (remove func(context.Context) error, err error)
}

// Issuer gets certificates.
type Issuer struct {
	// Directory is the ACME directory URL; empty is Let's Encrypt.
	Directory string
	// Key is the ACME account's key.
	Key   crypto.Signer
	Email string
	DNS   DNS
	// Propagated waits until a TXT record can be seen; nil waits by
	// asking public resolvers.
	Propagated func(ctx context.Context, fqdn, value string) error
	Log        *slog.Logger
}

// Certificate is an issued certificate.
type Certificate struct {
	CertPEM  []byte // the leaf, then the chain
	KeyPEM   []byte
	NotAfter time.Time
}

// NewAccountKey makes an ACME account key, PEM-encoded.
func NewAccountKey() ([]byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return encodeKey(k)
}

// ParseKey reads a PEM-encoded EC private key.
func ParseKey(raw []byte) (crypto.Signer, error) {
	b, _ := pem.Decode(raw)
	if b == nil {
		return nil, errors.New("not a PEM key")
	}
	return x509.ParseECPrivateKey(b.Bytes)
}

func encodeKey(k *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// ChallengeName is the TXT record name a name's DNS challenge uses.
func ChallengeName(name string) string {
	return "_acme-challenge." + strings.TrimPrefix(strings.TrimSuffix(name, "."), "*.")
}

// Issue gets a certificate for names, such as *.apps.example.com.
func (i *Issuer) Issue(ctx context.Context, names []string) (Certificate, error) {
	log := i.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	dir := i.Directory
	if dir == "" {
		dir = LetsEncrypt
	}
	client := &acme.Client{Key: i.Key, DirectoryURL: dir}
	acct := &acme.Account{}
	if i.Email != "" {
		acct.Contact = []string{"mailto:" + i.Email}
	}
	if _, err := client.Register(ctx, acct, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return Certificate{}, fmt.Errorf("register with the certificate authority: %w", err)
	}
	order, err := client.AuthorizeOrder(ctx, acme.DomainIDs(names...))
	if err != nil {
		return Certificate{}, fmt.Errorf("order a certificate: %w", err)
	}
	for _, u := range order.AuthzURLs {
		if err := i.authorize(ctx, client, u, log); err != nil {
			return Certificate{}, err
		}
	}
	if order, err = client.WaitOrder(ctx, order.URI); err != nil {
		return Certificate{}, fmt.Errorf("wait for the order: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Certificate{}, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
	}, key)
	if err != nil {
		return Certificate{}, err
	}
	chain, _, err := client.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		return Certificate{}, fmt.Errorf("get the certificate: %w", err)
	}
	return bundle(chain, key)
}

// authorize answers one authorization's DNS challenge.
func (i *Issuer) authorize(ctx context.Context, client *acme.Client, url string, log *slog.Logger) error {
	authz, err := client.GetAuthorization(ctx, url)
	if err != nil {
		return fmt.Errorf("get an authorization: %w", err)
	}
	if authz.Status == acme.StatusValid {
		return nil
	}
	i0 := slices.IndexFunc(authz.Challenges, func(c *acme.Challenge) bool { return c.Type == "dns-01" })
	if i0 < 0 {
		return fmt.Errorf("the certificate authority offered no DNS challenge for %s", authz.Identifier.Value)
	}
	chal := authz.Challenges[i0]
	value, err := client.DNS01ChallengeRecord(chal.Token)
	if err != nil {
		return err
	}
	fqdn := ChallengeName(authz.Identifier.Value)
	remove, err := i.DNS.SetTXT(ctx, fqdn, value)
	if err != nil {
		return fmt.Errorf("set %s: %w", fqdn, err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := remove(rctx); err != nil {
			log.Warn("acme: remove the challenge record", "name", fqdn, "err", err)
		}
	}()
	wait := i.Propagated
	if wait == nil {
		wait = propagated
	}
	if err := wait(ctx, fqdn, value); err != nil {
		return err
	}
	if _, err := client.Accept(ctx, chal); err != nil {
		return fmt.Errorf("accept the challenge for %s: %w", authz.Identifier.Value, err)
	}
	if _, err := client.WaitAuthorization(ctx, authz.URI); err != nil {
		return fmt.Errorf("the certificate authority did not accept %s: %w", fqdn, err)
	}
	return nil
}

// bundle PEM-encodes a certificate chain and its key, and reads the
// leaf's expiry.
func bundle(chain [][]byte, key *ecdsa.PrivateKey) (Certificate, error) {
	if len(chain) == 0 {
		return Certificate{}, errors.New("the certificate authority sent no certificate")
	}
	leaf, err := x509.ParseCertificate(chain[0])
	if err != nil {
		return Certificate{}, err
	}
	var out Certificate
	for _, der := range chain {
		out.CertPEM = append(out.CertPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	if out.KeyPEM, err = encodeKey(key); err != nil {
		return Certificate{}, err
	}
	out.NotAfter = leaf.NotAfter
	return out, nil
}

// Expiry reads when a PEM certificate's leaf expires.
func Expiry(certPEM []byte) (time.Time, error) {
	b, _ := pem.Decode(certPEM)
	if b == nil {
		return time.Time{}, errors.New("not a PEM certificate")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return time.Time{}, err
	}
	return c.NotAfter, nil
}

// resolvers are asked whether a challenge record can be seen yet.
var resolvers = []string{"1.1.1.1:53", "8.8.8.8:53"}

// propagated waits, up to two minutes, until public resolvers return the TXT
// record; then it goes on anyway, as the certificate authority may still
// see it.
func propagated(ctx context.Context, fqdn, value string) error {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		seen := 0
		for _, addr := range resolvers {
			r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
			}}
			lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			txts, _ := r.LookupTXT(lctx, fqdn)
			cancel()
			if slices.Contains(txts, value) {
				seen++
			}
		}
		if seen == len(resolvers) || time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// Covers reports whether a wildcard name, such as *.apps.example.com,
// covers host: exactly one label in front of its parent.
func Covers(wildcard, host string) bool {
	parent, ok := strings.CutPrefix(strings.ToLower(wildcard), "*.")
	if !ok {
		return strings.EqualFold(wildcard, host)
	}
	label, rest, ok := strings.Cut(strings.ToLower(host), ".")
	return ok && label != "" && rest == parent
}

// ValidWildcard checks a wildcard name: *. and then a domain of at least
// two labels.
func ValidWildcard(name string) error {
	parent, ok := strings.CutPrefix(name, "*.")
	if !ok || strings.Count(parent, ".") < 1 || strings.Contains(parent, "*") || len(name) > 253 {
		return fmt.Errorf("a wildcard is *. and a domain, such as *.apps.example.com; %q is not", name)
	}
	for _, label := range strings.Split(parent, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return fmt.Errorf("%q is not a domain", parent)
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return fmt.Errorf("%q is not a lowercase domain", parent)
			}
		}
	}
	return nil
}
