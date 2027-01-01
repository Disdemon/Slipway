package mesh

import (
	"fmt"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// DokForge's own iptables chains. Each is jumped to from one of the host's
// chains, and rewritten whole when the mesh changes.
const (
	chainForward = "DOKFORGE-FWD" // from DOCKER-USER: who may reach which network
	chainInput   = "DOKFORGE-IN"  // from INPUT: WireGuard and the DNS server
	chainNAT     = "DOKFORGE-NAT" // from nat POSTROUTING: masquerading
	chainMSS     = "DOKFORGE-MSS" // from mangle FORWARD: MSS for the tunnel
	mtu          = 1420           // WireGuard's usual, for a 1500-byte link
	ifaceMatch   = "dkf+"         // the tunnel and every mesh bridge
	// defaultBridge is Docker's own network, which BuildKit is on.
	defaultBridge = "docker0"
	dnsPort       = 53
	keepalive     = 25 // seconds, so peers behind NAT stay reachable
	recordTTL     = 5  // seconds: names follow deploys quickly
	upstreamWait  = 3  // seconds per upstream DNS server
)

// metadataRanges are where clouds answer a server's questions about itself,
// which on some includes keys to the cloud account: link-local addresses
// nearly everywhere, Alibaba Cloud's own, and the one Azure talks to its
// servers' own agent at.
var metadataRanges = []string{"169.254.0.0/16", "100.100.100.200/32", "168.63.129.16/32"}

// Jump is a rule in one of the host's chains that sends packets to one of
// DokForge's.
type Jump struct {
	Table, Chain, Target string
}

// Jumps are the rules DokForge puts first in the host's chains.
var Jumps = []Jump{
	{"filter", "DOCKER-USER", chainForward},
	{"filter", "INPUT", chainInput},
	{"nat", "POSTROUTING", chainNAT},
	{"mangle", "FORWARD", chainMSS},
}

// Rules renders DokForge's chains for iptables-restore --noflush.
//
// Traffic between containers of one environment is accepted, across nodes
// through the tunnel; any other traffic into an environment's network from
// outside the node is dropped, apart from replies and published ports.
// Docker already keeps a node's networks apart. Containers keep their own
// addresses across the mesh, so they are masqueraded only on the way out of
// it. See docs/adr/0016-mesh.md.
//
// Unless metadata is set, containers do not reach the cloud's metadata
// address. See docs/adr/0111-metadata-and-registry-writes.md.
func Rules(m *agentv1.Mesh, metadata bool) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	node, wg := m.GetNodeCidr(), Interface

	w("*filter")
	w(":%s - [0:0]", chainForward)
	w(":%s - [0:0]", chainInput)
	w("-F %s", chainForward)
	w("-F %s", chainInput)
	if !metadata {
		// Apps, and the default bridge, where builds run. DNS stays open:
		// on Google Cloud and Azure one of these is the server's resolver. Refused,
		// not dropped, so that a cloud SDK that looks there goes on at once.
		for _, from := range []string{"-s " + node, "-i " + defaultBridge} {
			for _, to := range metadataRanges {
				w("-A %s %s -d %s -p tcp ! --dport %d -j REJECT --reject-with tcp-reset", chainForward, from, to, dnsPort)
			}
		}
	}
	w("-A %s -d %s -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT", chainForward, node)
	w("-A %s -s %s -o %s -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT", chainForward, node, wg)
	// A database's public port that only some networks may reach: the
	// others' new connections are dropped. conntrack still knows the port
	// they were sent to before Docker rewrote it. See
	// docs/adr/0036-public-databases.md.
	for _, p := range m.GetPublicPorts() {
		match := fmt.Sprintf("-d %s -p tcp -m conntrack --ctstate DNAT --ctorigdstport %d", node, p.GetPort())
		for _, cidr := range p.GetAllow() {
			w("-A %s -s %s %s -j RETURN", chainForward, cidr, match)
		}
		w("-A %s %s -j DROP", chainForward, match)
	}
	// Published ports: Docker's own rules decide.
	w("-A %s -d %s -m conntrack --ctstate DNAT -j RETURN", chainForward, node)
	for _, n := range m.GetNetworks() {
		for _, peer := range n.GetPeerSubnets() {
			w("-A %s -i %s -s %s -d %s -j ACCEPT", chainForward, wg, peer, n.GetSubnet())
			w("-A %s -i %s -o %s -s %s -d %s -j ACCEPT", chainForward, n.GetBridge(), wg, n.GetSubnet(), peer)
		}
		// Another environment's network on this node.
		w("-A %s -i %s -d %s ! -o %s -j DROP", chainForward, n.GetBridge(), node, n.GetBridge())
	}
	w("-A %s -i %s -j DROP", chainForward, wg)
	w("-A %s -o %s -j DROP", chainForward, wg)
	w("-A %s -d %s ! -i %s -j DROP", chainForward, node, ifaceMatch)
	w("-A %s -j RETURN", chainForward)

	// The server's own traffic to its mesh address, such as Docker pushing
	// to its registry.
	w("-A %s -i lo -j RETURN", chainInput)
	// Replies to the server's own connections, such as Docker pulling from
	// another server's registry.
	w("-A %s -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT", chainInput)
	w("-A %s -p udp --dport %d -j ACCEPT", chainInput, m.GetListenPort())
	// A builder's registry, for the other servers' Docker to pull from.
	// Containers do not reach it: they send into the tunnel only to their
	// environment's subnets, and the registry also wants a node's
	// certificate. RegistryPushPort is not here: only the builder writes.
	w("-A %s -i %s -d %s -p tcp --dport %d -j ACCEPT", chainInput, wg, m.GetNodeAddress(), RegistryPort)
	// The files of a service that moves, for the server it moves to: open
	// only while a move needs it, and it wants a node's certificate too.
	w("-A %s -i %s -d %s -p tcp --dport %d -j ACCEPT", chainInput, wg, m.GetNodeAddress(), MovePort)
	w("-A %s -s %s -d %s -p udp --dport %d -j ACCEPT", chainInput, node, m.GetNodeAddress(), dnsPort)
	w("-A %s -s %s -d %s -p tcp --dport %d -j ACCEPT", chainInput, node, m.GetNodeAddress(), dnsPort)
	// Neither other nodes nor containers reach the host's own services
	// through the mesh.
	w("-A %s -i %s -j DROP", chainInput, wg)
	w("-A %s -d %s -j DROP", chainInput, m.GetNodeAddress())
	w("-A %s -j RETURN", chainInput)
	w("COMMIT")

	w("*nat")
	w(":%s - [0:0]", chainNAT)
	w("-F %s", chainNAT)
	w("-A %s -s %s -d %s -j RETURN", chainNAT, node, m.GetCidr())
	w("-A %s -s %s ! -o %s -j MASQUERADE", chainNAT, node, ifaceMatch)
	w("-A %s -j RETURN", chainNAT)
	w("COMMIT")

	w("*mangle")
	w(":%s - [0:0]", chainMSS)
	w("-F %s", chainMSS)
	w("-A %s -o %s -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu", chainMSS, wg)
	w("-A %s -i %s -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu", chainMSS, wg)
	w("-A %s -j RETURN", chainMSS)
	w("COMMIT")
	return b.String()
}
