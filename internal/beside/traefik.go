package beside

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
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

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/proxy"
)

// priority puts Slipway's routes before the platform's own, whose priority is
// the length of their rule.
const priority = 1_000_000

// render is the file for the other proxy's folder; nil without domains, as
// Traefik takes no empty list. It has only what every Traefik from 2.11 on
// knows: one unknown word in a file, and Traefik reads none of the folder.
func render(p Platform, alias string, domains []string) []byte {
	if len(domains) == 0 {
		return nil
	}
	var b bytes.Buffer
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	w("# Written by Slipway, which runs beside %s on this server.", p.Title)
	w("# It hands these domains on to Slipway. Changes here do not last.")
	w("http:")
	w("  routers:")
	for _, d := range domains {
		name := "slipway-" + strings.NewReplacer(".", "-", "_", "-").Replace(d)
		w("    %s:", name)
		w("      rule: %q", "Host(`"+d+"`)")
		w("      entryPoints: [%q]", p.HTTPS)
		w("      service: slipway-edge")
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
		w("      service: slipway-edge")
		w("      priority: %d", priority)
		w("      middlewares: [slipway-https]")
	}
	w("  middlewares:")
	w("    slipway-https:")
	w("      redirectScheme:")
	w("        scheme: https")
	w("        permanent: true")
	w("  services:")
	w("    slipway-edge:")
	w("      loadBalancer:")
	w("        servers:")
	w("          - url: %q", fmt.Sprintf("http://%s:%d", alias, proxy.BesidePort))
	return b.Bytes()
}

// Answer is what came back for a domain.
type Answer struct {
	// Body is what answered, and Default that it did so with Traefik's own
	// certificate, which no browser accepts.
	Body    string
	Default bool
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
	out := Answer{Body: string(body)}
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
		st.Message = fmt.Sprintf("%s's proxy does not hand requests on to Slipway. It should read the file %s/%s: look at the log of the container %s", m.Title(), m.Platform.Dir, fileName, m.Platform.Proxy)
	default:
		st.Message = fmt.Sprintf("%s's proxy does not hand on the requests for %s", m.Title(), strings.Join(lost[:min(len(lost), 3)], ", "))
	}
}

// letsEncrypt is the folder in which Caddy keeps its certificates of Let's
// Encrypt.
const letsEncrypt = "caddy/certificates/acme-v02.api.letsencrypt.org-directory"

// Certificates is a tar archive for Caddy's data folder with those of the
// other proxy's certificates that the domains have, so that visitors meet no
// gap when Slipway takes over. Caddy renews them when they are due. It returns
// how many there are.
func (m *Manager) Certificates(domains []string) ([]byte, int, error) {
	raw, err := os.ReadFile(m.path(m.Platform.Certificates))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var file map[string]struct {
		Certificates []struct {
			Certificate string `json:"certificate"`
			Key         string `json:"key"`
		} `json:"Certificates"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, 0, fmt.Errorf("read %s's certificates: %w", m.Title(), err)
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
			if _, err := tls.X509KeyPair(crt, key); err != nil {
				continue
			}
			meta, err := json.Marshal(map[string]any{"sans": leaf.DNSNames, "issuer_data": map[string]any{"url": "", "ca": "https://acme-v02.api.letsencrypt.org/directory"}})
			if err != nil {
				return nil, 0, err
			}
			for _, d := range domains {
				d = strings.ToLower(d)
				if !slices.Contains(leaf.DNSNames, d) {
					continue
				}
				if err := dirs(letsEncrypt + "/" + d); err != nil {
					return nil, 0, err
				}
				for ext, data := range map[string][]byte{".crt": crt, ".key": key, ".json": meta} {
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
	}
	return out.Bytes(), n, tw.Close()
}
