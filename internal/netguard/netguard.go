// Package netguard keeps the requests DokForge makes for people away from
// where they have no business. dokd and the agents run on servers, next to
// what only answers the server itself: other programs on loopback, and the
// address where a cloud hands out a server's credentials. An address somebody
// types, or one it redirects to, must not lead there. See
// docs/adr/0125-hardening-the-panel.md.
//
// The address is checked as it is dialed, after its name was looked up, so
// neither a name that points inside nor one that changes its mind gets by.
package netguard

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"
)

// ErrRefused is why a request was not made.
var ErrRefused = errors.New("DokForge makes no requests to that address")

// metadata is where clouds tell a server about itself, besides the link-local
// addresses: Alibaba Cloud, Azure, Oracle, Amazon and Google over IPv6.
var metadata = []netip.Prefix{
	netip.MustParsePrefix("100.100.100.200/32"), netip.MustParsePrefix("168.63.129.16/32"), netip.MustParsePrefix("192.0.0.192/32"),
	netip.MustParsePrefix("fd00:ec2::/32"), netip.MustParsePrefix("fd20:ce::254/128"),
}

// notPublic are ranges besides those netip knows that lead somewhere else
// than the internet, or to an IPv4 address inside an IPv6 one.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/16"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
}

func in(list []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(list, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Public reports whether a is on the public internet.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !in(notPublic, a) && !in(metadata, a)
}

// Metadata reports whether a is, or may be, where a cloud keeps what a server
// may know.
func Metadata(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLinkLocalUnicast() || in(metadata, a)
}

// Local reports whether a is this machine, or Metadata.
func Local(a netip.Addr) bool {
	a = a.Unmap()
	return !a.IsGlobalUnicast() || a.Is4() && a.As4()[0] == 0 || Metadata(a)
}

// A Control is the check net.Dialer makes before it connects.
type Control = func(network, address string, c syscall.RawConn) error

func refuse(bad func(netip.Addr) bool) Control {
	return func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		if a := ap.Addr().WithZone(""); bad(a) {
			return fmt.Errorf("%w: %s", ErrRefused, a.Unmap())
		}
		return nil
	}
}

var (
	// NoMetadata is for addresses an Admin sets, which may be on the server
	// itself or in its private network.
	NoMetadata = refuse(Metadata)
	// NoLocal is for addresses a Developer can set.
	NoLocal = refuse(Local)
	// OnlyPublic is for addresses a stranger can set.
	OnlyPublic = refuse(func(a netip.Addr) bool { return !Public(a) })
)

// Transport is http.DefaultTransport with a check of where it connects to.
func Transport(c Control) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: c}).DialContext
	return t
}

// StayHTTPS is a CheckRedirect that follows a request from https only to
// https, and takes along no header with a secret that Go does not know as one.
func StayHTTPS(req *http.Request, via []*http.Request) error {
	first := via[0]
	switch {
	case len(via) >= 10:
		return errors.New("it redirects too many times")
	case first.URL.Scheme == "https" && req.URL.Scheme != "https":
		return errors.New("it redirects to an address that is not https")
	case req.URL.Host != first.URL.Host:
		for _, h := range []string{"Private-Token", "X-Api-Key"} {
			req.Header.Del(h)
		}
	}
	return nil
}
