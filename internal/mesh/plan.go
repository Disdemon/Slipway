package mesh

import (
	"fmt"
	"net/netip"
	"strconv"
)

// DefaultCIDR is the address range of the mesh, unless dokd is given
// another with --mesh-cidr. It must not overlap any network the servers are
// on. See docs/adr/0016-mesh.md.
const DefaultCIDR = "10.240.0.0/12"

// DefaultPort is the UDP port WireGuard listens on.
const DefaultPort = 51820

// RegistryPort is the TCP port of a builder's image registry, on its mesh
// address. See docs/adr/0017-registry.md.
const RegistryPort = 5443

// MovePort is the TCP port, on a node's mesh address, where it hands a
// service's files to the node the service moves to. See
// docs/adr/0060-moving-a-service.md.
const MovePort = 5444

// RegistryPushPort is the TCP port of the same registry's writable side, for
// the builder itself: the mesh firewall opens it to no other server. See
// docs/adr/0111-metadata-and-registry-writes.md.
const RegistryPushPort = 5445

// RegistryPushAddress is where the builder with this mesh address pushes the
// images it builds.
func RegistryPushAddress(nodeAddress string) string {
	return nodeAddress + ":" + strconv.Itoa(RegistryPushPort)
}

// RegistryAddress is the host:port that nodes pull from on the builder with
// this mesh address.
func RegistryAddress(nodeAddress string) string {
	return nodeAddress + ":" + strconv.Itoa(RegistryPort)
}

// Each node gets a /20 of the mesh, and each environment on a node a /26 of
// that: 61 containers, counting a rollout's second one.
const (
	nodeBits = 20
	envBits  = 26
)

// Plan divides the mesh into node blocks and environment subnets.
type Plan struct {
	prefix netip.Prefix
}

// NewPlan checks a mesh range: an IPv4 prefix big enough for two nodes.
func NewPlan(cidr string) (Plan, error) {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return Plan{}, fmt.Errorf("mesh range %q: %w", cidr, err)
	}
	if !p.Addr().Is4() || p.Bits() > nodeBits-1 {
		return Plan{}, fmt.Errorf("mesh range %s must be an IPv4 range of /%d or larger", cidr, nodeBits-1)
	}
	return Plan{prefix: p.Masked()}, nil
}

// MustPlan is NewPlan for a range known to be valid.
func MustPlan(cidr string) Plan {
	p, err := NewPlan(cidr)
	if err != nil {
		panic(err)
	}
	return p
}

// CIDR is the whole mesh.
func (p Plan) CIDR() string { return p.prefix.String() }

// MaxNodes is how many node blocks the mesh has.
func (p Plan) MaxNodes() int { return 1 << (nodeBits - p.prefix.Bits()) }

// Slots is the number of subnets in a node block, slot 0 being the node's
// own.
const Slots = 1 << (envBits - nodeBits)

func (p Plan) offset(index, slot int) netip.Addr {
	n := uint32(index)<<(32-nodeBits) | uint32(slot)<<(32-envBits)
	b := p.prefix.Addr().As4()
	base := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	v := base + n
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// NodeCIDR is node block index.
func (p Plan) NodeCIDR(index int) string {
	return netip.PrefixFrom(p.offset(index, 0), nodeBits).String()
}

// NodeAddress is the node's own address in its block.
func (p Plan) NodeAddress(index int) string {
	return p.offset(index, 0).Next().String()
}

// Subnet is an environment's subnet on a node.
func (p Plan) Subnet(index, slot int) string {
	return netip.PrefixFrom(p.offset(index, slot), envBits).String()
}

// ProxyAddress is the edge proxy's address on an environment's network:
// the subnet's last host address, so other nodes know it without asking.
// See docs/adr/0034-replicas.md.
func ProxyAddress(subnet string) (string, error) {
	p, err := netip.ParsePrefix(subnet)
	if err != nil || !p.Addr().Is4() || p.Bits() > 30 {
		return "", fmt.Errorf("mesh subnet %q: want an IPv4 prefix of /30 or larger", subnet)
	}
	b := p.Masked().Addr().As4()
	v := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	v += 1<<(32-p.Bits()) - 2
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}).String(), nil
}

// Bridge names the Linux bridge of a slot's network; interface names have
// at most 15 characters.
func Bridge(slot int) string { return "dkf" + strconv.Itoa(slot) }

// Interface is the WireGuard interface's name.
const Interface = "dkf-mesh"

// NetworkName names the Docker network of an environment on a node. The dot
// cannot be in a project or environment name, so no two environments share
// one.
func NetworkName(project, env string) string {
	if env == "" || env == "production" {
		return "dokforge-" + project
	}
	return "dokforge-" + project + "." + env
}
