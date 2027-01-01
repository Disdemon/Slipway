package mesh

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// DNS answers the containers of a node. Docker's own resolver in each
// container answers the names of containers on the same network and passes
// the rest here: names of the container's environment on other nodes are
// answered from the desired state, other .internal names do not exist, and
// everything else goes to the host's resolvers. See docs/adr/0016-mesh.md.
type DNS struct {
	Log *slog.Logger
	// Upstream lists the resolvers to forward to, as host:port; nil means
	// the nameservers of /etc/resolv.conf.
	Upstream []string

	mu       sync.RWMutex
	networks []dnsNetwork

	listenMu sync.Mutex
	addr     string
	udp      *net.UDPConn
	tcp      net.Listener
}

type dnsNetwork struct {
	subnet netip.Prefix
	domain string
	// records has every address of a name: a service with replicas has
	// one for each.
	records map[string][]netip.Addr
}

// Update takes the names to answer from a node's mesh.
func (d *DNS) Update(m *agentv1.Mesh) {
	var nets []dnsNetwork
	for _, n := range m.GetNetworks() {
		p, err := netip.ParsePrefix(n.GetSubnet())
		if err != nil {
			continue
		}
		dn := dnsNetwork{subnet: p, domain: strings.ToLower(n.GetDomain()), records: map[string][]netip.Addr{}}
		for _, r := range n.GetRecords() {
			if a, err := netip.ParseAddr(r.GetAddress()); err == nil {
				name := strings.ToLower(r.GetName())
				if !slices.Contains(dn.records[name], a) {
					dn.records[name] = append(dn.records[name], a)
				}
			}
		}
		nets = append(nets, dn)
	}
	d.mu.Lock()
	d.networks = nets
	d.mu.Unlock()
}

// Listen serves on addr:53 over UDP and TCP, moving if addr changed.
func (d *DNS) Listen(addr string) error {
	d.listenMu.Lock()
	defer d.listenMu.Unlock()
	if addr == d.addr && d.udp != nil {
		return nil
	}
	d.closeLocked()
	hostPort := net.JoinHostPort(addr, "53")
	udp, err := net.ListenPacket("udp4", hostPort)
	if err != nil {
		return err
	}
	tcp, err := net.Listen("tcp4", hostPort)
	if err != nil {
		udp.Close()
		return err
	}
	d.addr, d.udp, d.tcp = addr, udp.(*net.UDPConn), tcp
	go d.serveUDP(d.udp)
	go d.serveTCP(tcp)
	d.Log.Info("mesh DNS listening", "addr", hostPort)
	return nil
}

// Close stops serving.
func (d *DNS) Close() {
	d.listenMu.Lock()
	defer d.listenMu.Unlock()
	d.closeLocked()
}

func (d *DNS) closeLocked() {
	if d.udp != nil {
		d.udp.Close()
		d.tcp.Close()
	}
	d.addr, d.udp, d.tcp = "", nil, nil
}

func (d *DNS) serveUDP(conn *net.UDPConn) {
	buf := make([]byte, 4096)
	for {
		n, from, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return // closed
		}
		query := append([]byte(nil), buf[:n]...)
		go func() {
			resp := d.Handle(query, from.Addr(), "udp")
			if resp != nil {
				_, _ = conn.WriteToUDPAddrPort(resp, from)
			}
		}()
	}
}

func (d *DNS) serveTCP(lis net.Listener) {
	for {
		c, err := lis.Accept()
		if err != nil {
			return // closed
		}
		go func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			from, _ := netip.ParseAddrPort(c.RemoteAddr().String())
			r := bufio.NewReader(c)
			for {
				query, err := readTCPMessage(r)
				if err != nil {
					return
				}
				resp := d.Handle(query, from.Addr(), "tcp")
				if resp == nil || writeTCPMessage(c, resp) != nil {
					return
				}
			}
		}()
	}
}

func readTCPMessage(r io.Reader) ([]byte, error) {
	var size uint16
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return nil, err
	}
	msg := make([]byte, size)
	_, err := io.ReadFull(r, msg)
	return msg, err
}

func writeTCPMessage(w io.Writer, msg []byte) error {
	out := make([]byte, 2+len(msg))
	binary.BigEndian.PutUint16(out, uint16(len(msg)))
	copy(out[2:], msg)
	_, err := w.Write(out)
	return err
}

// Handle answers one query from a container, or forwards it. It returns nil
// when there is nothing to send back.
func (d *DNS) Handle(query []byte, from netip.Addr, proto string) []byte {
	resp, forward := d.answer(query, from)
	if !forward {
		return resp
	}
	if out, err := d.forward(query, proto); err == nil {
		return out
	} else if d.Log != nil {
		d.Log.Debug("mesh DNS: forward failed", "err", err)
	}
	return reply(query, dnsmessage.RCodeServerFailure, nil)
}

// answer answers a query itself, or says to forward it.
func (d *DNS) answer(query []byte, from netip.Addr) (resp []byte, forward bool) {
	var p dnsmessage.Parser
	if _, err := p.Start(query); err != nil {
		return nil, false
	}
	q, err := p.Question()
	if err != nil {
		return reply(query, dnsmessage.RCodeFormatError, nil), false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	var nw *dnsNetwork
	for i := range d.networks {
		if d.networks[i].subnet.Contains(from.Unmap()) {
			nw = &d.networks[i]
		}
	}
	if nw == nil {
		// Only the node's containers may ask.
		return reply(query, dnsmessage.RCodeRefused, nil), false
	}
	name := strings.TrimSuffix(strings.ToLower(q.Name.String()), ".")
	var addrs []netip.Addr
	switch {
	case !strings.Contains(name, "."):
		// A bare service name. Docker gives containers ndots:0, and musl
		// then never tries the search domain, so it arrives here as is.
		a, found := nw.records[name]
		if !found {
			return nil, true
		}
		addrs = a
	case name == "internal" || strings.HasSuffix(name, ".internal"):
		label, ok := strings.CutSuffix(name, "."+nw.domain)
		a, found := nw.records[label]
		if _, service, sub := strings.Cut(label, "."); sub {
			// Only file storage has names below its own: its buckets.
			a, found = nw.records["*."+service]
		}
		if !ok || !found {
			return reply(query, dnsmessage.RCodeNameError, nil), false
		}
		addrs = a
	default:
		return nil, true
	}
	if q.Type != dnsmessage.TypeA && q.Type != dnsmessage.TypeALL {
		return reply(query, dnsmessage.RCodeSuccess, nil), false // the name exists, without that type
	}
	return reply(query, dnsmessage.RCodeSuccess, addrs), false
}

// reply builds the response to query, with an A record for each address.
func reply(query []byte, rcode dnsmessage.RCode, addrs []netip.Addr) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil {
		return nil
	}
	q, qerr := p.Question()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{
		ID: h.ID, Response: true, OpCode: h.OpCode, Authoritative: true,
		RecursionDesired: h.RecursionDesired, RecursionAvailable: true, RCode: rcode,
	})
	b.EnableCompression()
	if qerr == nil {
		if b.StartQuestions() != nil || b.Question(q) != nil {
			return nil
		}
		if len(addrs) > 0 {
			if b.StartAnswers() != nil {
				return nil
			}
			for _, addr := range addrs {
				if b.AResource(dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: recordTTL},
					dnsmessage.AResource{A: addr.As4()}) != nil {
					return nil
				}
			}
		}
	}
	out, err := b.Finish()
	if err != nil {
		return nil
	}
	return out
}

// forward sends a query to the host's resolvers in turn.
func (d *DNS) forward(query []byte, proto string) ([]byte, error) {
	servers := d.Upstream
	if servers == nil {
		servers = resolvConf("/etc/resolv.conf")
	}
	if len(servers) == 0 {
		return nil, errors.New("no upstream resolver")
	}
	var lastErr error
	for _, s := range servers {
		ctx, cancel := context.WithTimeout(context.Background(), upstreamWait*time.Second)
		out, err := exchange(ctx, proto, s, query)
		cancel()
		if err == nil {
			return out, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func exchange(ctx context.Context, proto, server string, query []byte) ([]byte, error) {
	var dialer net.Dialer
	c, err := dialer.DialContext(ctx, proto, server)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	if proto == "tcp" {
		if err := writeTCPMessage(c, query); err != nil {
			return nil, err
		}
		return readTCPMessage(c)
	}
	if _, err := c.Write(query); err != nil {
		return nil, err
	}
	buf := make([]byte, 65535)
	n, err := c.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// resolvConf reads the nameservers of a resolv.conf, as host:53.
func resolvConf(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) >= 2 && fields[0] == "nameserver" {
			if a, err := netip.ParseAddr(fields[1]); err == nil {
				out = append(out, net.JoinHostPort(a.WithZone("").String(), "53"))
			}
		}
	}
	return out
}
