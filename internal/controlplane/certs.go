package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/certs"
	"github.com/Disdemon/DokForge/internal/cloudflare"
	"github.com/Disdemon/DokForge/internal/state"
)

// Wildcard certificates: dokd gets them from Let's Encrypt through
// Cloudflare's DNS, renews them, and sends them to the servers that serve
// names under them. See docs/adr/0044-cloud-servers-dns-and-wildcards.md.

const (
	// certInterval is how often certificates are checked for renewal.
	certInterval = time.Hour
	// certRetry is how long after a failure issuing is tried again.
	certRetry = time.Hour
)

type certState struct {
	kick chan struct{}
}

// Wildcards lists the wildcard certificates, without their keys.
func (cp *ControlPlane) Wildcards(ctx context.Context) ([]state.WildcardCert, error) {
	list, err := cp.store.WildcardCerts(ctx)
	for i := range list {
		list[i].CertPEM, list[i].KeyPEM = "", ""
	}
	if list == nil {
		list = []state.WildcardCert{}
	}
	return list, err
}

// AddWildcard adds a wildcard certificate to issue, such as
// *.apps.example.com. Its domain must be in a Cloudflare zone.
func (cp *ControlPlane) AddWildcard(ctx context.Context, name string) (state.WildcardCert, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if err := certs.ValidWildcard(name); err != nil {
		return state.WildcardCert{}, &invalidArgError{err}
	}
	c, err := cp.dnsClient(ctx)
	if err != nil {
		return state.WildcardCert{}, err
	}
	if c == nil {
		return state.WildcardCert{}, &invalidArgError{errors.New("wildcard certificates need a Cloudflare API token, to answer the DNS challenge; add one first")}
	}
	zones, err := cp.zones(ctx, c)
	if err != nil {
		return state.WildcardCert{}, unavailableError{err.Error()}
	}
	if _, ok := cloudflare.ZoneFor(zones, name); !ok {
		return state.WildcardCert{}, &invalidArgError{fmt.Errorf("no Cloudflare zone the token can edit has %s", strings.TrimPrefix(name, "*."))}
	}
	if err := cp.store.AddWildcardCert(ctx, name, false, cp.now()); err != nil {
		return state.WildcardCert{}, err
	}
	cp.kickCerts()
	list, err := cp.Wildcards(ctx)
	if err != nil {
		return state.WildcardCert{}, err
	}
	i := slices.IndexFunc(list, func(w state.WildcardCert) bool { return w.Name == name })
	return list[i], nil
}

// RemoveWildcard stops using and renewing a wildcard certificate. The names
// under it get their own certificates again.
func (cp *ControlPlane) RemoveWildcard(ctx context.Context, name string) error {
	if err := cp.store.DeleteWildcardCert(ctx, strings.ToLower(name)); err != nil {
		return err
	}
	cp.shipCertificates(ctx)
	return nil
}

// RenewWildcard issues a wildcard certificate again now.
func (cp *ControlPlane) RenewWildcard(ctx context.Context, name string) error {
	if err := cp.store.RetryWildcardCert(ctx, strings.ToLower(name)); err != nil {
		return err
	}
	cp.forceRenew.Store(strings.ToLower(name), true)
	cp.kickCerts()
	return nil
}

func (cp *ControlPlane) kickCerts() {
	select {
	case cp.certs.kick <- struct{}{}:
	default:
	}
}

// certLoop issues and renews certificates until ctx ends.
func (cp *ControlPlane) certLoop(ctx context.Context) {
	t := time.NewTicker(certInterval)
	defer t.Stop()
	for {
		cp.certPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-cp.certs.kick:
		}
	}
}

// certPass adds the preview domains' wildcards, then issues every
// certificate that is new, failed and due again, or near its expiry.
func (cp *ControlPlane) certPass(ctx context.Context) {
	c, err := cp.dnsClient(ctx)
	if err != nil || c == nil {
		return
	}
	cp.previewWildcards(ctx, c)
	list, err := cp.store.WildcardCerts(ctx)
	if err != nil {
		cp.log.Warn("certs: list", "err", err)
		return
	}
	now := cp.now()
	shipped := false
	for _, w := range list {
		_, forced := cp.forceRenew.LoadAndDelete(w.Name)
		due := w.NotAfter == nil || w.NotAfter.Sub(now) < certs.RenewBefore || forced
		if !due || (w.NextTry != nil && now.Before(*w.NextTry)) {
			continue
		}
		issued, err := cp.issue(ctx, c, w.Name)
		if err != nil {
			msg := err.Error()
			if w.CertPEM != "" {
				msg = "Renewing failed; the current certificate is still used. " + msg
			}
			if ferr := cp.store.FailWildcardCert(ctx, w.Name, msg, now.Add(certRetry)); ferr != nil {
				cp.log.Warn("certs: record a failure", "name", w.Name, "err", ferr)
			}
			cp.log.Warn("certs: issue", "name", w.Name, "err", err)
			continue
		}
		if err := cp.store.SaveWildcardCert(ctx, w.Name, string(issued.CertPEM), string(issued.KeyPEM), issued.NotAfter, cp.now()); err != nil {
			cp.log.Error("certs: save", "name", w.Name, "err", err)
			continue
		}
		cp.log.Info("certs: issued", "name", w.Name, "not_after", issued.NotAfter)
		cp.auditSystem(ctx, "certificate.issue", "", "", w.Name, map[string]any{"not_after": issued.NotAfter})
		shipped = true
	}
	if shipped {
		cp.shipCertificates(ctx)
	}
}

// previewWildcards keeps a wildcard for each preview domain a Cloudflare
// zone has, and drops the automatic ones no preview domain needs.
func (cp *ControlPlane) previewWildcards(ctx context.Context, c *cloudflare.Client) {
	domains, err := cp.store.PreviewDomains(ctx)
	if err != nil {
		return
	}
	zones, err := cp.zones(ctx, c)
	if err != nil {
		return
	}
	var wanted []string
	for _, d := range domains {
		if _, ok := cloudflare.ZoneFor(zones, d); ok && certs.ValidWildcard("*."+d) == nil {
			wanted = append(wanted, "*."+d)
		}
	}
	list, err := cp.store.WildcardCerts(ctx)
	if err != nil {
		return
	}
	for _, name := range wanted {
		if !slices.ContainsFunc(list, func(w state.WildcardCert) bool { return w.Name == name }) {
			if err := cp.store.AddWildcardCert(ctx, name, true, cp.now()); err == nil {
				cp.log.Info("certs: added a preview domain's wildcard", "name", name)
			}
		}
	}
	for _, w := range list {
		if w.Auto && !slices.Contains(wanted, w.Name) {
			_ = cp.store.DeleteWildcardCert(ctx, w.Name)
		}
	}
}

// issue gets one certificate, answering the challenge in Cloudflare.
func (cp *ControlPlane) issue(ctx context.Context, c *cloudflare.Client, name string) (certs.Certificate, error) {
	raw, err := cp.store.ACMEAccountKey(ctx, certs.NewAccountKey, cp.now())
	if err != nil {
		return certs.Certificate{}, err
	}
	key, err := certs.ParseKey([]byte(raw))
	if err != nil {
		return certs.Certificate{}, err
	}
	ictx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	iss := &certs.Issuer{Directory: cp.acmeDirectory, Key: key, Email: cp.acmeEmail, DNS: cloudflareDNS{cp, c}, Log: cp.log,
		Propagated: cp.propagated}
	return iss.Issue(ictx, []string{name})
}

// cloudflareDNS sets challenge records in Cloudflare.
type cloudflareDNS struct {
	cp *ControlPlane
	c  *cloudflare.Client
}

func (d cloudflareDNS) SetTXT(ctx context.Context, fqdn, value string) (func(context.Context) error, error) {
	zones, err := d.cp.zones(ctx, d.c)
	if err != nil {
		return nil, err
	}
	zone, ok := cloudflare.ZoneFor(zones, fqdn)
	if !ok {
		return nil, fmt.Errorf("no Cloudflare zone the token can edit has %s", fqdn)
	}
	rec, err := d.c.Create(ctx, zone.ID, cloudflare.Record{Type: "TXT", Name: fqdn, Content: value, TTL: 60, Comment: cloudflare.Comment})
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error { return d.c.Delete(ctx, zone.ID, rec.ID) }, nil
}

// shipCertificates tells every node its certificates changed.
func (cp *ControlPlane) shipCertificates(ctx context.Context) {
	ids, err := cp.store.BumpAllGenerations(ctx)
	if err != nil {
		cp.log.Error("certs: tell the servers", "err", err)
		return
	}
	cp.notify(state.Change{Nodes: ids})
}

// certificateState adds to a node's desired state the issued wildcard
// certificates that cover its routes, its status pages and the dashboard.
func (cp *ControlPlane) certificateState(ctx context.Context, doc *agentv1.DesiredState) error {
	list, err := cp.store.WildcardCerts(ctx)
	if err != nil || len(list) == 0 {
		return err
	}
	dashboards, err := cp.store.Dashboards(ctx)
	if err != nil {
		return err
	}
	// The server knows the dashboard's installed domain by itself, so it is in
	// none of what dokd tells it.
	domains := slices.Concat(doc.GetStatusDomains(), []string{dashboards[doc.GetNodeId()]})
	for _, r := range doc.GetRoutes() {
		domains = append(domains, r.GetDomain())
	}
	now := cp.now()
	for _, w := range list {
		if w.CertPEM == "" || w.NotAfter == nil || !now.Before(*w.NotAfter) {
			continue
		}
		if !slices.ContainsFunc(domains, func(d string) bool { return certs.Covers(w.Name, d) }) {
			continue
		}
		if doc.Proxy == nil {
			doc.Proxy = &agentv1.ProxySettings{}
		}
		doc.Proxy.Certificates = append(doc.Proxy.Certificates, &agentv1.ProxyCertificate{Names: []string{w.Name}, CertPem: w.CertPEM, KeyPem: w.KeyPEM})
	}
	return nil
}
