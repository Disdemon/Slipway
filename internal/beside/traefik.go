package beside

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/proxy"
)

// priority puts DokForge's routes before the platform's own, whose priority is
// the length of their rule.
const priority = 1_000_000

// render is the file for the other proxy's folder; nil without domains, as
// Traefik takes no empty list. It has only what every Traefik from 2.11 on
// knows: one unknown word in a file, and Traefik reads none of the folder.
func render(p Platform, alias string, domains []string, plain func(string) bool) []byte {
	if len(domains) == 0 {
		return nil
	}
	var b bytes.Buffer
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	w("# Written by DokForge, which runs beside %s on this server.", p.Title)
	w("# It hands these domains on to DokForge. Changes here do not last.")
	w("http:")
	w("  routers:")
	for _, d := range domains {
		// Two domains must not get one name: Traefik reads no file of the
		// folder when it cannot read one.
		sum := sha256.Sum256([]byte(d))
		name := "dokforge-" + strings.NewReplacer(".", "-", "_", "-").Replace(d) + "-" + hex.EncodeToString(sum[:4])
		w("    %s:", name)
		w("      rule: %q", "Host(`"+d+"`)")
		w("      entryPoints: [%q]", p.HTTPS)
		w("      service: dokforge-edge")
		w("      priority: %d", priority)
		if proxy.Internal(d) {
			w("      tls: {}") // nobody gives those a certificate
		} else {
			w("      tls:")
			w("        certResolver: %s", p.Resolver)
		}
		w("    %s-http:", name)
		w("      rule: %q", "Host(`"+d+"`)")
		w("      entryPoints: [%q]", p.HTTP)
		w("      service: dokforge-edge")
		w("      priority: %d", priority)
		// A domain that has no HTTPS there gets none here: something before
		// this server may see to it, and would go round in circles.
		if !plain(d) {
			w("      middlewares: [dokforge-https]")
		}
	}
	w("  middlewares:")
	w("    dokforge-https:")
	w("      redirectScheme:")
	w("        scheme: https")
	w("        permanent: false") // browsers would remember it, also after switching back
	w("  services:")
	w("    dokforge-edge:")
	w("      loadBalancer:")
	w("        servers:")
	w("          - url: %q", fmt.Sprintf("http://%s:%d", alias, proxy.BesidePort))
	return b.Bytes()
}

// Answer is what came back for a domain.
type Answer struct {
	// Body is what answered, with Status, and Default that it did so with
	// Traefik's own certificate, which no browser accepts.
	Body    string
	Default bool
	Status  int
}

// ask is the default Probe.
func (m *Manager) ask(ctx context.Context, domain, path string) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	t := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:443")
		},
		// It only looks whether its own token comes back.
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, ServerName: domain}, //nolint:gosec // nothing is sent or believed
		DisableKeepAlives: true,
	}
	defer t.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+path, nil)
	if err != nil {
		return Answer{}, err
	}
	resp, err := t.RoundTrip(req)
	if err != nil {
		return Answer{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil {
		return Answer{}, err
	}
	out := Answer{Body: string(body), Status: resp.StatusCode}
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		out.Default = strings.Contains(resp.TLS.PeerCertificates[0].Subject.CommonName, "TRAEFIK DEFAULT CERT")
	}
	return out, nil
}

// check looks, on the side, whether requests for the domains arrive, and puts
// what it last saw into the status.
func (m *Manager) check(ctx context.Context, domains []string, st *agentv1.BesideStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.busy && m.Now().Sub(m.checked) > checkEvery && len(domains) > 0 {
		m.busy = true
		ctx := context.WithoutCancel(ctx)
		go func() {
			seen := map[string]Answer{}
			for _, d := range domains {
				a, err := m.Probe(ctx, d, proxy.BesideCheck)
				if err != nil {
					m.Log.Debug("a domain did not answer through the other proxy", "domain", d, "err", err)
				}
				seen[d] = a
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			m.busy, m.checked, m.arrived = false, m.Now(), seen
		}()
	}
	if m.arrived == nil || m.Now().Sub(m.wrote) < settle {
		return
	}
	var lost []string
	for _, d := range domains {
		a, ok := m.arrived[d]
		switch {
		case !ok:
		case a.Body != m.token:
			lost = append(lost, d)
		case a.Default && !proxy.Internal(d):
			st.WithoutCertificate = append(st.WithoutCertificate, d)
		}
	}
	switch {
	case len(lost) == 0:
	case len(lost) == len(domains):
		st.Message = fmt.Sprintf("%s's proxy does not hand requests on to DokForge. It should read the file %s/%s: look at the log of the container %s", m.Title(), m.Platform.Dir, fileName, m.Platform.Proxy)
	default:
		st.Message = fmt.Sprintf("%s's proxy does not hand on the requests for %s", m.Title(), strings.Join(lost[:min(len(lost), 3)], ", "))
	}
}

// letsEncrypt is the folder in which Caddy keeps its certificates of Let's
// Encrypt.
const letsEncrypt = "caddy/certificates/acme-v02.api.letsencrypt.org-directory"

// Certificates is a tar archive for Caddy's data folder with those of the
// other proxy's certificates that the domains have, so that visitors meet no
// gap when DokForge takes over. Caddy renews them when they are due. It returns
// how many there are.
func (m *Manager) Certificates(domains []string) ([]byte, int, error) {
	certs, err := m.certificates()
	if err != nil || len(certs) == 0 {
		return nil, 0, err
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	dirs := func(name string) error {
		return tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: m.Now()})
	}
	at := ""
	for _, part := range strings.Split(letsEncrypt, "/") {
		at += part
		if err := dirs(at); err != nil {
			return nil, 0, err
		}
		at += "/"
	}
	n := 0
	for _, c := range certs {
		meta, err := json.Marshal(map[string]any{"sans": c.names, "issuer_data": map[string]any{"url": "", "ca": "https://acme-v02.api.letsencrypt.org/directory"}})
		if err != nil {
			return nil, 0, err
		}
		for _, d := range domains {
			d = strings.ToLower(d)
			if !slices.Contains(c.names, d) {
				continue
			}
			if err := dirs(letsEncrypt + "/" + d); err != nil {
				return nil, 0, err
			}
			for ext, data := range map[string][]byte{".crt": c.crt, ".key": c.key, ".json": meta} {
				if err := tw.WriteHeader(&tar.Header{Name: letsEncrypt + "/" + d + "/" + d + ext, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(data)), ModTime: m.Now()}); err != nil {
					return nil, 0, err
				}
				if _, err := tw.Write(data); err != nil {
					return nil, 0, err
				}
			}
			n++
		}
	}
	return out.Bytes(), n, tw.Close()
}

// certificate is one of the other proxy's that is still good.
type certificate struct {
	names    []string
	crt, key []byte
}

// certificates are those the other proxy got by itself.
func (m *Manager) certificates() ([]certificate, error) {
	raw, err := readTheirs(m.path(m.Platform.Certificates))
	if errors.Is(err, os.ErrNotExist) || err == nil && len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var file map[string]struct {
		Certificates []struct {
			Certificate string `json:"certificate"`
			Key         string `json:"key"`
		} `json:"Certificates"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("read %s's certificates: %w", m.Title(), err)
	}
	var out []certificate
	for _, resolver := range file {
		for _, c := range resolver.Certificates {
			crt, err1 := base64.StdEncoding.DecodeString(c.Certificate)
			key, err2 := base64.StdEncoding.DecodeString(c.Key)
			block, _ := pem.Decode(crt)
			if err1 != nil || err2 != nil || block == nil {
				continue
			}
			leaf, err := x509.ParseCertificate(block.Bytes)
			if err != nil || leaf.NotAfter.Before(m.Now().Add(24*time.Hour)) {
				continue
			}
			if _, err := tls.X509KeyPair(crt, key); err == nil {
				out = append(out, certificate{names: leaf.DNSNames, crt: crt, key: key})
			}
		}
	}
	return out, nil
}

// withoutCertificate are the domains that need a new certificate once DokForge
// has the ports: the other proxy has none that can come along.
func (m *Manager) withoutCertificate(domains []string) []string {
	certs, err := m.certificates()
	if err != nil {
		m.Log.Debug("the other proxy's certificates", "err", err)
	}
	var out []string
	for _, d := range domains {
		if !proxy.Internal(d) && !slices.ContainsFunc(certs, func(c certificate) bool { return slices.Contains(c.names, d) }) {
			out = append(out, d)
		}
	}
	return out
}
