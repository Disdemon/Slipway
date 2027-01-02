package proxy

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// LookupSuffix ends every name Caddy looks a route's upstreams up under.
const LookupSuffix = ".upstreams.dokforge."

// LookupRefresh is how long Caddy keeps the addresses it looked up. A
// change reaches every request within it.
const LookupRefresh = time.Second

// Resolver answers Caddy's lookups of the containers behind each route, over
// a Unix socket in the directory the proxy has mounted. Caddy asks again
// every LookupRefresh, so a blue/green switch or a replica that moves needs
// no reload of Caddy's configuration: every reload shuts Caddy's old servers
// down, and Go's HTTP/1.1 server drops the requests it reads after that
// began. See docs/adr/0005-edge-proxy-and-tls.md.
type Resolver struct {
	Log *slog.Logger

	mu      sync.RWMutex
	records map[string][]netip.Addr

	listenMu sync.Mutex
	path     string
	ln       net.Listener
}

// Set replaces the names answered, each with its addresses: a name with
// none exists but has no address yet. Names are as LookupName makes them.
func (r *Resolver) Set(records map[string][]netip.Addr) {
	m := make(map[string][]netip.Addr, len(records))
	for name, addrs := range records {
		m[strings.TrimSuffix(strings.ToLower(name), ".")] = addrs
	}
	r.mu.Lock()
	r.records = m
	r.mu.Unlock()
}

// Listen serves on the Unix socket at path, replacing a socket an earlier
// process left there. It does nothing if it already serves there.
func (r *Resolver) Listen(path string) error {
	r.listenMu.Lock()
	defer r.listenMu.Unlock()
	if r.ln != nil && r.path == path {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		// Someone removed the socket: listen again.
	}
	r.closeLocked()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	// As the admin socket: the directory is only open to the agent, and
	// Caddy may run as another user.
	_ = os.Chmod(path, 0o666)
	r.path, r.ln = path, ln
	go r.serve(ln)
	return nil
}

// Close stops serving.
func (r *Resolver) Close() {
	r.listenMu.Lock()
	defer r.listenMu.Unlock()
	r.closeLocked()
}

func (r *Resolver) closeLocked() {
	if r.ln != nil {
		r.ln.Close()
	}
	r.path, r.ln = "", nil
}

func (r *Resolver) serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return // closed
		}
		go r.serveConn(c)
	}
}

// serveConn answers the queries on one connection. Go's resolver, which
// Caddy uses, takes a Unix socket for a datagram one and sends each query
// bare; a resolver that knows it is a stream puts each query's length first,
// as over TCP. Both are answered in the framing they came in.
func (r *Resolver) serveConn(c net.Conn) {
	defer c.Close()
	buf := make([]byte, 64<<10)
	for {
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		msg := buf[:n]
		stream := false
		if n >= 2 && int(binary.BigEndian.Uint16(msg)) == n-2 && validQuery(msg[2:]) {
			msg, stream = msg[2:], true
		}
		resp := r.Answer(msg)
		if resp == nil {
			return
		}
		if stream {
			resp = append(binary.BigEndian.AppendUint16(nil, uint16(len(resp))), resp...)
		}
		if _, err := c.Write(resp); err != nil {
			return
		}
	}
}

func validQuery(msg []byte) bool {
	var p dnsmessage.Parser
	h, err := p.Start(msg)
	if err != nil || h.Response {
		return false
	}
	_, err = p.Question()
	return err == nil
}

// Answer answers one query, or returns nil if it cannot be parsed.
func (r *Resolver) Answer(query []byte) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil {
		return nil
	}
	q, err := p.Question()
	if err != nil {
		return dnsReply(h, nil, dnsmessage.RCodeFormatError, nil)
	}
	name := strings.TrimSuffix(strings.ToLower(q.Name.String()), ".")
	r.mu.RLock()
	addrs, found := r.records[name]
	r.mu.RUnlock()
	switch {
	case !found:
		return dnsReply(h, &q, dnsmessage.RCodeNameError, nil)
	case q.Type != dnsmessage.TypeA:
		return dnsReply(h, &q, dnsmessage.RCodeSuccess, nil) // the name has only A records
	}
	return dnsReply(h, &q, dnsmessage.RCodeSuccess, addrs)
}

func dnsReply(h dnsmessage.Header, q *dnsmessage.Question, rcode dnsmessage.RCode, addrs []netip.Addr) []byte {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{
		ID: h.ID, Response: true, OpCode: h.OpCode, Authoritative: true,
		RecursionDesired: h.RecursionDesired, RCode: rcode,
	})
	if q != nil {
		if b.StartQuestions() != nil || b.Question(*q) != nil {
			return nil
		}
		if b.StartAnswers() != nil {
			return nil
		}
		for _, a := range addrs {
			if !a.Is4() {
				continue
			}
			// No TTL: Caddy keeps answers for LookupRefresh itself.
			if b.AResource(dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET},
				dnsmessage.AResource{A: a.As4()}) != nil {
				return nil
			}
		}
	}
	out, err := b.Finish()
	if err != nil {
		return nil
	}
	return out
}

// LookupName is the name Caddy looks up the upstreams of key under, such as
// a workload's name. A key that is not a valid DNS label is hashed into one.
func LookupName(key string) string {
	label := strings.ToLower(key)
	if !validLabel(label) {
		label = "h" + hashHex(key)[:24]
	}
	return label + LookupSuffix
}

func validLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func hashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
