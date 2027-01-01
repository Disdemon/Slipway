package controlplane

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/netguard"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/state"
)

// The dashboard's own addresses: the one DokForge was installed with, which
// always works, and domains an Admin adds. One of them is the main one, which
// links, webhooks and sign-ins use. See
// docs/adr/0133-the-dashboards-own-address.md.

const (
	// AddressCheckPath is where dokd asks itself whether a domain leads here:
	// the path ends in a word that only it knows.
	AddressCheckPath = "/.well-known/dokforge/"
	// addressSoon is how often a new domain is looked at, for addressPatience,
	// addressLater one that still does not work then, and addressInterval one
	// that does.
	addressSoon     = 10 * time.Second
	addressPatience = 30 * time.Minute
	addressLater    = 2 * time.Minute
	addressInterval = 10 * time.Minute
)

// The states of a domain of the dashboard.
const (
	AddressWaiting = "waiting" // it was never seen to lead here
	AddressWorking = "working"
	AddressFailing = "failing" // it led here before
)

// addressState is what is known about the dashboard's domains.
type addressState struct {
	kick chan struct{}
	mu   sync.Mutex
	list []state.PanelAddress
	// looks is what the last look at each said.
	looks map[string]addressLook
	// asked are the words of the checks under way, and whether they arrived.
	asked map[string]bool
	// hooks says why webhooks still go to the address before, if they do.
	hooks string
	// moving is held while webhooks are moved.
	moving sync.Mutex
	// Tests replace these.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	client func(domain string, at []netip.Addr) *http.Client
}

type addressLook struct {
	at   time.Time
	ok   bool
	ever bool
	why  string
}

// PanelAddress is an address of the dashboard.
type PanelAddress struct {
	URL    string `json:"url"`
	Domain string `json:"domain"`
	// Installed is set on the one DokForge was installed with. It always works,
	// and cannot be removed.
	Installed bool `json:"installed,omitempty"`
	// Main is set on the one that links, webhooks and sign-ins use.
	Main bool `json:"main"`
	// State is waiting, working or failing, and empty for the installed one,
	// which is not looked at. Message says what is missing.
	State     string     `json:"state,omitempty"`
	Message   string     `json:"message,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	// DNS is what DokForge did about its records at Cloudflare. Without it, or
	// while its state is not managed, somebody points the domain at the server.
	DNS *HostDNS `json:"dns,omitempty"`
}

// PanelAddresses are all of them, the installed one first.
type PanelAddresses struct {
	Addresses []PanelAddress `json:"addresses"`
	// Server is the public address to point a domain at, if it is known, and
	// Node the server that has the dashboard.
	Server string `json:"server,omitempty"`
	Node   string `json:"node,omitempty"`
	// Blocked says why no domain can be added.
	Blocked string `json:"blocked,omitempty"`
	// Hooks says why webhooks still go to the address before.
	Hooks string `json:"hooks,omitempty"`
}

// loadAddresses reads the dashboard's domains.
func (cp *ControlPlane) loadAddresses(ctx context.Context) error {
	list, err := cp.store.PanelAddresses(ctx)
	if err != nil {
		return err
	}
	// After a restore the installed one can be one that was added before.
	list = slices.DeleteFunc(list, func(a state.PanelAddress) bool { return strings.EqualFold(a.Domain, cp.installedHost()) })
	cp.address.mu.Lock()
	defer cp.address.mu.Unlock()
	cp.address.list = list
	maps.DeleteFunc(cp.address.looks, func(d string, _ addressLook) bool {
		return !slices.ContainsFunc(list, func(a state.PanelAddress) bool { return a.Domain == d })
	})
	return nil
}

// installedHost is the host of the address DokForge was installed with, or "".
func (cp *ControlPlane) installedHost() string {
	u, err := url.Parse(cp.publicURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func (cp *ControlPlane) addressList() []state.PanelAddress {
	cp.address.mu.Lock()
	defer cp.address.mu.Unlock()
	return slices.Clone(cp.address.list)
}

// PublicURL is the dashboard's main address, such as https://dok.example.com,
// without a slash at the end; "" if none is known.
func (cp *ControlPlane) PublicURL() string {
	for _, a := range cp.addressList() {
		if a.Main {
			return "https://" + a.Domain
		}
	}
	return cp.publicURL
}

// OwnURL is the dashboard's address at host, if it has one there, or "". A
// passkey belongs to the name it was made at, and a sign-in provider sends
// people back to the one it knows, so each address must work by itself.
func (cp *ControlPlane) OwnURL(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "" {
		return ""
	}
	if strings.EqualFold(host, cp.installedHost()) {
		return cp.publicURL
	}
	for _, a := range cp.addressList() {
		if strings.EqualFold(a.Domain, host) {
			return "https://" + a.Domain
		}
	}
	return ""
}

// OwnURLs are all addresses of the dashboard, the main one first.
func (cp *ControlPlane) OwnURLs() []string {
	var out []string
	add := func(u string) {
		if u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	add(cp.PublicURL())
	add(cp.publicURL)
	for _, a := range cp.addressList() {
		add("https://" + a.Domain)
	}
	return out
}

// dokforgeDomains are the domains dokd serves besides the one it was installed
// with: the status pages', and the dashboard's own. The agent leads them all to
// dokd, which tells them apart.
func (cp *ControlPlane) dokforgeDomains(ctx context.Context) ([]string, error) {
	out, err := cp.store.StatusDomains(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range cp.addressList() {
		out = append(out, a.Domain)
	}
	return out, nil
}

// Addresses lists the dashboard's addresses.
func (cp *ControlPlane) Addresses(ctx context.Context) (PanelAddresses, error) {
	out := PanelAddresses{Addresses: []PanelAddress{}}
	dashboards, err := cp.store.Dashboards(ctx)
	if err != nil {
		return out, err
	}
	addrs, err := cp.nodeAddresses(ctx)
	if err != nil {
		return out, err
	}
	for _, node := range slices.Sorted(maps.Keys(dashboards)) {
		out.Node, out.Server = node, cmp.Or(addrs[node].IPv4, addrs[node].IPv6)
	}
	if out.Node == "" {
		out.Blocked = "No server's proxy leads to this dashboard, so DokForge cannot give it a domain. The installer sets that up; if it did, the server's agent is not connected."
	}
	main := cp.PublicURL()
	if cp.publicURL != "" {
		out.Addresses = append(out.Addresses, PanelAddress{URL: cp.publicURL, Domain: cp.installedHost(), Installed: true, Main: main == cp.publicURL})
	}
	_, _, err = cp.store.DNSToken(ctx)
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		return out, err
	}
	hasToken := err == nil
	cp.address.mu.Lock()
	out.Hooks = cp.address.hooks
	looks := maps.Clone(cp.address.looks)
	cp.address.mu.Unlock()
	for _, a := range cp.addressList() {
		v := PanelAddress{URL: "https://" + a.Domain, Domain: a.Domain, Main: a.Main, State: AddressWaiting}
		if l, ok := looks[a.Domain]; ok {
			v.CheckedAt, v.Message = &l.at, l.why
			switch {
			case l.ok:
				v.State = AddressWorking
			case l.ever || a.Main:
				v.State = AddressFailing
			}
		}
		if hasToken {
			if d, ok := cp.HostDNSStatus(a.Domain); ok {
				v.DNS = &d
			}
		}
		out.Addresses = append(out.Addresses, v)
	}
	return out, nil
}

// AddAddress gives the dashboard another domain. Its server gets a certificate
// for it, and a domain in a Cloudflare zone its records. Once it leads here it
// becomes the main address. Until then, and after, the others work too.
func (cp *ControlPlane) AddAddress(ctx context.Context, domain string) (PanelAddresses, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == cp.installedHost() {
		return PanelAddresses{}, &invalidArgError{fmt.Errorf("DokForge was installed with %s, so the dashboard has it already", domain)}
	}
	now, err := cp.Addresses(ctx)
	if err != nil {
		return PanelAddresses{}, err
	}
	if now.Blocked != "" {
		return PanelAddresses{}, &invalidArgError{errors.New(now.Blocked)}
	}
	if err := cp.store.AddPanelAddress(ctx, domain, cp.now()); err != nil {
		return PanelAddresses{}, storeErr(err)
	}
	return cp.addressesChanged(ctx, "address added", domain)
}

// RemoveAddress takes a domain off the dashboard. If it was the main one, the
// address DokForge was installed with is that again.
func (cp *ControlPlane) RemoveAddress(ctx context.Context, domain string) (PanelAddresses, error) {
	before := cp.PublicURL()
	if err := cp.store.DeletePanelAddress(ctx, strings.ToLower(domain)); err != nil {
		return PanelAddresses{}, storeErr(err)
	}
	out, err := cp.addressesChanged(ctx, "address removed", domain)
	if err == nil && cp.PublicURL() != before {
		cp.moveWebhooks()
	}
	return out, err
}

// UseAddress makes one of the dashboard's addresses the main one, also one that
// dokd cannot reach itself, as behind some routers.
func (cp *ControlPlane) UseAddress(ctx context.Context, domain string) (PanelAddresses, error) {
	if err := cp.useAddress(ctx, strings.ToLower(domain)); err != nil {
		return PanelAddresses{}, err
	}
	return cp.Addresses(ctx)
}

func (cp *ControlPlane) useAddress(ctx context.Context, domain string) error {
	if domain == cp.installedHost() {
		domain = ""
	}
	return cp.mainChanges(ctx, func() error { return storeErr(cp.store.SetMainPanelAddress(ctx, domain)) })
}

// mainChanges runs change, which may make another address the main one, and
// has everything use it that should.
func (cp *ControlPlane) mainChanges(ctx context.Context, change func() error) error {
	before := cp.PublicURL()
	if err := change(); err != nil {
		return err
	}
	if err := cp.loadAddresses(ctx); err != nil {
		return err
	}
	if now := cp.PublicURL(); now != before {
		cp.log.Info("the dashboard's main address changed", "from", before, "to", now)
		cp.moveWebhooks()
	}
	cp.events.Publish(Event{Kind: EventSettings})
	return nil
}

func (cp *ControlPlane) addressesChanged(ctx context.Context, what, domain string) (PanelAddresses, error) {
	if err := cp.loadAddresses(ctx); err != nil {
		return PanelAddresses{}, err
	}
	cp.log.Info("dashboard: "+what, "domain", domain)
	cp.routeStatusDomains(ctx)
	cp.kickDNS()
	cp.kickAddresses()
	cp.events.Publish(Event{Kind: EventSettings})
	return cp.Addresses(ctx)
}

// ---- Looking whether a domain leads here ----

func (cp *ControlPlane) kickAddresses() {
	select {
	case cp.address.kick <- struct{}{}:
	default:
	}
}

// addressLoop looks at the dashboard's domains until ctx ends.
func (cp *ControlPlane) addressLoop(ctx context.Context) {
	for {
		t := time.NewTimer(cp.lookAtAddresses(ctx))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-cp.address.kick:
			t.Stop()
		}
	}
}

// lookAtAddresses looks at each domain, makes one the main address that was
// waiting to be, and returns when to look again.
func (cp *ControlPlane) lookAtAddresses(ctx context.Context) time.Duration {
	next := addressInterval
	for _, a := range cp.addressList() {
		ok, why := cp.leadsHere(ctx, a.Domain)
		if ctx.Err() != nil {
			return next
		}
		cp.address.mu.Lock()
		before, looked := cp.address.looks[a.Domain]
		cp.address.looks[a.Domain] = addressLook{at: cp.now(), ok: ok, ever: ok || before.ever, why: why}
		cp.address.mu.Unlock()
		if !looked || before.ok != ok || before.why != why {
			cp.log.Info("dashboard: looked at its domain", "domain", a.Domain, "works", ok, "why", why)
			cp.events.Publish(Event{Kind: EventSettings})
		}
		switch {
		case ok && a.WantsMain:
			became := false
			err := cp.mainChanges(ctx, func() (err error) {
				became, err = cp.store.PromotePanelAddress(ctx, a.Domain)
				return err
			})
			if err != nil {
				cp.log.Error("dashboard: change the main address", "domain", a.Domain, "err", err)
				next = min(next, addressLater)
				continue
			}
			if became {
				cp.auditSystem(ctx, "address.main", "", "", a.Domain, nil)
			}
		case ok:
		case cp.now().Sub(a.CreatedAt) < addressPatience:
			next = min(next, addressSoon)
		default:
			next = min(next, addressLater)
		}
	}
	return next
}

// AddressCheckArrived notes that a request for AddressCheckPath came in, and
// reports whether dokd made it.
func (cp *ControlPlane) AddressCheckArrived(word string) bool {
	cp.address.mu.Lock()
	defer cp.address.mu.Unlock()
	if _, ok := cp.address.asked[word]; !ok {
		return false
	}
	cp.address.asked[word] = true
	return true
}

// leadsHere asks for a page at the domain and sees whether that request comes
// in here, over HTTPS with a certificate browsers accept. If not, why says what
// is missing.
func (cp *ControlPlane) leadsHere(ctx context.Context, domain string) (ok bool, why string) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	at, err := cp.address.lookup(ctx, domain)
	if len(at) == 0 {
		var missing *net.DNSError
		if err != nil && !(errors.As(err, &missing) && missing.IsNotFound) {
			return false, "Its DNS could not be looked up: " + err.Error()
		}
		return false, "It has no DNS record yet, or the record is so new that it is not known everywhere."
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	word := hex.EncodeToString(b)
	cp.address.mu.Lock()
	cp.address.asked[word] = false
	cp.address.mu.Unlock()
	arrived := func() bool {
		cp.address.mu.Lock()
		defer cp.address.mu.Unlock()
		return cp.address.asked[word]
	}
	defer func() {
		cp.address.mu.Lock()
		delete(cp.address.asked, word)
		cp.address.mu.Unlock()
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+domain+AddressCheckPath+word, nil)
	if err != nil {
		return false, err.Error()
	}
	client := cp.address.client(domain, at)
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	code := 0
	if err == nil {
		code = res.StatusCode
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		_ = res.Body.Close()
		if arrived() {
			return true, ""
		}
	}
	return false, cp.whyNotHere(ctx, at, code, err)
}

// whyNotHere says what is likely wrong with a domain that points at the
// addresses and answered with the code, or not at all.
func (cp *ControlPlane) whyNotHere(ctx context.Context, at []netip.Addr, code int, err error) string {
	ours := map[netip.Addr]bool{}
	if addrs, aerr := cp.nodeAddresses(ctx); aerr == nil {
		if dashboards, derr := cp.store.Dashboards(ctx); derr == nil {
			for node := range dashboards {
				for _, s := range []string{addrs[node].IPv4, addrs[node].IPv6} {
					if ip, perr := netip.ParseAddr(s); perr == nil {
						ours[ip] = true
					}
				}
			}
		}
	}
	here, through := false, false
	names := make([]string, len(at))
	for i, ip := range at {
		ip = ip.Unmap()
		names[i] = ip.String()
		here = here || ours[ip]
		through = through || proxy.FromCloudflare(ip)
	}
	points := strings.Join(names, ", ")
	var cert *tls.CertificateVerificationError
	var alert tls.AlertError
	var op *net.OpError
	noCert := errors.As(err, &cert) || errors.As(err, &alert) || errors.As(err, &op) && op.Op == "remote error"
	switch {
	case err == nil && through && code >= 520 && code <= 530:
		return fmt.Sprintf("It goes through Cloudflare, which does not reach this server (error %d).", code)
	case err == nil && through:
		return fmt.Sprintf("It goes through Cloudflare, which answered by itself (HTTP %d). A rule or a bot check there may be in the way.", code)
	case err == nil:
		return fmt.Sprintf("Something else answers there, at %s (HTTP %d).", points, code)
	case !here && !through && len(ours) > 0:
		return "It points at " + points + ", which is not this server."
	case noCert:
		return "It points here. Its certificate is on the way, which usually takes less than a minute."
	case through:
		return "It goes through Cloudflare, which did not answer in time."
	}
	return "It points here, but nothing answers on port 443. Open ports 80 and 443 of the server, or use a tunnel. " +
		"Behind some routers a server cannot reach itself: if the address opens in your browser, use it anyway."
}

// lookupPublic asks resolvers of the internet for a name's addresses, and this
// server's own DNS if they know none. The server's own would remember for up to
// an hour that a name it was asked for too early has none.
func lookupPublic(ctx context.Context, host string) ([]netip.Addr, error) {
	for _, server := range []string{"1.1.1.1:53", "8.8.8.8:53"} {
		r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, server)
		}}
		actx, cancel := context.WithTimeout(ctx, 4*time.Second)
		ips, err := r.LookupNetIP(actx, "ip", host+".")
		cancel()
		if err == nil && len(ips) > 0 {
			return ips, nil
		}
	}
	return lookupHost(ctx, host)
}

// addressClient asks a domain at the addresses a lookup found.
func addressClient(domain string, at []netip.Addr) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, Control: netguard.NoMetadata}
	t := netguard.Transport(netguard.NoMetadata)
	t.Proxy = nil
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		err = fmt.Errorf("%s has no address", domain)
		// IPv4 first: many servers have no way out over IPv6.
		for _, ip := range slices.SortedStableFunc(slices.Values(at), func(a, b netip.Addr) int { return a.Unmap().BitLen() - b.Unmap().BitLen() }) {
			var c net.Conn
			if c, err = d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port)); err == nil {
				return c, nil
			}
		}
		return nil, err
	}
	return &http.Client{Transport: t, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// ---- What follows the main address ----

// moveWebhooks has GitHub and the other git hosts deliver to the main address
// from now on, in the background. Until they do, deliveries come in at the one
// before, which works as long as it is not removed.
func (cp *ControlPlane) moveWebhooks() {
	cp.statusWG.Add(1)
	go cp.pass(func() {
		defer cp.statusWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		cp.address.moving.Lock()
		defer cp.address.moving.Unlock()
		why := ""
		if err := cp.moveAppWebhook(ctx); err != nil {
			cp.log.Warn("move the GitHub App's webhook", "err", err)
			why = "GitHub still delivers to the address before: " + err.Error() + ". Change the webhook URL in the app's settings at GitHub to " + cp.PublicURL() + AppHookPath + "."
		}
		cp.address.mu.Lock()
		cp.address.hooks = why
		cp.address.mu.Unlock()
		cp.events.Publish(Event{Kind: EventSettings})
		list, err := cp.store.GitConnections(ctx)
		if err != nil {
			cp.log.Warn("move webhooks: list connections", "err", err)
			return
		}
		repos, err := cp.store.GitRepositories(ctx)
		if err != nil {
			cp.log.Warn("move webhooks: list repositories", "err", err)
			return
		}
		for _, c := range list {
			for _, r := range repos {
				if !c.Covers(r) {
					continue
				}
				// Only those DokForge added.
				if _, err := cp.store.ConnectionHook(ctx, c.ID, r); err == nil {
					cp.ensureHook(ctx, c, r, true)
				}
			}
		}
	})
}

// moveAppWebhook changes where GitHub delivers the app's events, unless
// somebody set an address of their own there.
func (cp *ControlPlane) moveAppWebhook(ctx context.Context) error {
	base := cp.PublicURL()
	if base == "" {
		return nil
	}
	jwt, err := cp.appJWT(ctx)
	if errors.Is(err, errNoApp) {
		return nil
	}
	if err != nil {
		return err
	}
	now, err := cp.github.AppHook(ctx, jwt)
	if err != nil {
		return err
	}
	if u, err := url.Parse(now); err != nil || u.Path != AppHookPath || now == base+AppHookPath {
		return nil
	}
	if err := cp.github.SetAppHook(ctx, jwt, base+AppHookPath); err != nil {
		return err
	}
	cp.log.Info("the GitHub App's webhook moved", "from", now, "to", base+AppHookPath)
	cp.auditSystem(ctx, "github.webhook.move", "", "", "", map[string]any{"from": now, "to": base + AppHookPath})
	return nil
}
