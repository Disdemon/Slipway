package links

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/asm"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/rlimit"
)

// maxPairs is how many pairs of containers the kernel keeps count of; it
// forgets those least used first.
const maxPairs = 16384

// key and value are what the kernel keeps, in its own byte order; addresses
// are as they are in a packet.
type key struct{ From, To [4]byte }

type value struct{ Bytes, Opened uint64 }

type kernel struct {
	counts *ebpf.Map
	prog   *ebpf.Program
	at     link.Link
}

// NewCounter starts counting packets between addresses in the mesh. It puts a
// small program on the root of the cgroups, which the kernel runs for every
// packet a socket sends: it adds up lengths and lets every packet pass. The
// kernel takes it away when the agent ends.
func NewCounter(mesh netip.Prefix) (*Counter, error) {
	if !mesh.Addr().Is4() {
		return nil, fmt.Errorf("mesh range %s is not IPv4", mesh)
	}
	root, err := cgroupRoot()
	if err != nil {
		return nil, err
	}
	// Before Linux 5.11 maps counted as locked memory.
	if err := rlimit.RemoveMemlock(); err != nil {
		return nil, fmt.Errorf("allow memory for counting: %w", err)
	}
	k := &kernel{}
	k.counts, err = ebpf.NewMap(&ebpf.MapSpec{
		Name: "slw_links", Type: ebpf.LRUHash, KeySize: 8, ValueSize: 16, MaxEntries: maxPairs,
	})
	if err != nil {
		return nil, fmt.Errorf("make the table of counts: %w", err)
	}
	k.prog, err = ebpf.NewProgram(&ebpf.ProgramSpec{
		Name: "slw_links", Type: ebpf.CGroupSKB, AttachType: ebpf.AttachCGroupInetEgress,
		License: "Apache-2.0", Instructions: program(k.counts.FD(), mesh.Masked()),
	})
	if err != nil {
		_ = k.Close()
		return nil, fmt.Errorf("load the counting program: %w", err)
	}
	dir, err := os.Open(root)
	if err != nil {
		_ = k.Close()
		return nil, fmt.Errorf("open the cgroups: %w", err)
	}
	defer dir.Close()
	// A link, which needs Linux 5.7: without one the program would stay after
	// an agent that was killed, and each start would add another.
	k.at, err = link.AttachRawLink(link.RawLinkOptions{Target: int(dir.Fd()), Attach: ebpf.AttachCGroupInetEgress, Program: k.prog})
	if err != nil {
		_ = k.Close()
		return nil, fmt.Errorf("start the counting program: %w", err)
	}
	return &Counter{src: k, last: map[Pair]Count{}}, nil
}

func (k *kernel) read() (map[Pair]Count, error) {
	out := map[Pair]Count{}
	var p key
	var n value
	all := k.counts.Iterate()
	for all.Next(&p, &n) {
		out[Pair{netip.AddrFrom4(p.From), netip.AddrFrom4(p.To)}] = Count(n)
	}
	// The table changes while it is read: what was missed is there next time.
	if err := all.Err(); err != nil && !errors.Is(err, ebpf.ErrIterationAborted) {
		return nil, fmt.Errorf("read the table of counts: %w", err)
	}
	return out, nil
}

func (k *kernel) Close() error {
	var errs []error
	if k.at != nil {
		errs = append(errs, k.at.Close())
	}
	if k.prog != nil {
		errs = append(errs, k.prog.Close())
	}
	return errors.Join(append(errs, k.counts.Close())...)
}

// Offsets in the kernel's struct __sk_buff.
const (
	skbLen      = 0
	skbProtocol = 16
)

// program is what the kernel runs for each packet sent. It never holds a
// packet back: every way out returns 1.
func program(counts int, mesh netip.Prefix) asm.Instructions {
	// Numbers as they are read from a packet on this machine.
	addr := mesh.Addr().As4()
	base := binary.NativeEndian.Uint32(addr[:])
	var m [4]byte
	binary.BigEndian.PutUint32(m[:], ^uint32(0)<<(32-mesh.Bits()))
	mask := binary.NativeEndian.Uint32(m[:])
	ipv4 := int32(binary.NativeEndian.Uint16([]byte{0x08, 0x00}))

	const (
		// On the stack: the IP header, whose addresses are the key of the
		// table, then a byte of the TCP header, then a new row.
		ip    = -28
		pair  = ip + 12
		flags = -32
		row   = -48

		tcp = 6
		syn = 0x02
		ack = 0x10
	)
	inMesh := func(at int16) asm.Instructions {
		return asm.Instructions{
			asm.LoadMem(asm.R1, asm.RFP, at, asm.Word),
			asm.LoadImm(asm.R2, int64(mask), asm.DWord),
			asm.And.Reg(asm.R1, asm.R2),
			asm.LoadImm(asm.R2, int64(base), asm.DWord),
			asm.JNE.Reg(asm.R1, asm.R2, "pass"),
		}
	}
	load := func(offset asm.Instruction, to, size int32) asm.Instructions {
		return asm.Instructions{
			offset,
			asm.Mov.Reg(asm.R1, asm.R6),
			asm.Mov.Reg(asm.R3, asm.RFP),
			asm.Add.Imm(asm.R3, to),
			asm.Mov.Imm(asm.R4, size),
			asm.FnSkbLoadBytes.Call(),
		}
	}

	ins := asm.Instructions{
		asm.Mov.Reg(asm.R6, asm.R1),
		asm.LoadMem(asm.R2, asm.R6, skbProtocol, asm.Word),
		asm.JNE.Imm(asm.R2, ipv4, "pass"),
	}
	ins = append(ins, load(asm.Mov.Imm(asm.R2, 0), ip, 20)...)
	ins = append(ins, asm.JNE.Imm(asm.R0, 0, "pass"))
	ins = append(ins, inMesh(pair)...)
	ins = append(ins, inMesh(pair+4)...)
	ins = append(ins,
		asm.LoadMem(asm.R7, asm.R6, skbLen, asm.Word), // bytes
		asm.Mov.Imm(asm.R8, 0),                        // connections opened

		// A connection starts with a packet that has SYN and not ACK.
		asm.LoadMem(asm.R1, asm.RFP, ip+9, asm.Byte),
		asm.JNE.Imm(asm.R1, tcp, "count"),
		asm.LoadMem(asm.R9, asm.RFP, ip, asm.Byte),
		asm.And.Imm(asm.R9, 0x0f),
		asm.LSh.Imm(asm.R9, 2),
		asm.Add.Imm(asm.R9, 13),
	)
	ins = append(ins, load(asm.Mov.Reg(asm.R2, asm.R9), flags, 1)...)
	ins = append(ins,
		asm.JNE.Imm(asm.R0, 0, "count"),
		asm.LoadMem(asm.R1, asm.RFP, flags, asm.Byte),
		asm.And.Imm(asm.R1, syn|ack),
		asm.JNE.Imm(asm.R1, syn, "count"),
		asm.Mov.Imm(asm.R8, 1),

		asm.LoadMapPtr(asm.R1, counts).WithSymbol("count"),
		asm.Mov.Reg(asm.R2, asm.RFP),
		asm.Add.Imm(asm.R2, pair),
		asm.FnMapLookupElem.Call(),
		asm.JEq.Imm(asm.R0, 0, "new"),
		asm.StoreXAdd(asm.R0, asm.R7, asm.DWord),
		asm.Add.Imm(asm.R0, 8),
		asm.StoreXAdd(asm.R0, asm.R8, asm.DWord),
		asm.Ja.Label("pass"),

		asm.StoreMem(asm.RFP, row, asm.R7, asm.DWord).WithSymbol("new"),
		asm.StoreMem(asm.RFP, row+8, asm.R8, asm.DWord),
		asm.LoadMapPtr(asm.R1, counts),
		asm.Mov.Reg(asm.R2, asm.RFP),
		asm.Add.Imm(asm.R2, pair),
		asm.Mov.Reg(asm.R3, asm.RFP),
		asm.Add.Imm(asm.R3, row),
		asm.Mov.Imm(asm.R4, 0),
		asm.FnMapUpdateElem.Call(),

		asm.Mov.Imm(asm.R0, 1).WithSymbol("pass"),
		asm.Return(),
	)
	return ins
}

// cgroupRoot is where the kernel's version 2 cgroups are.
func cgroupRoot() (string, error) {
	b, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		return "", fmt.Errorf("find the cgroups: %w", err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 2 && f[2] == "cgroup2" {
			return f[1], nil
		}
	}
	return "", errors.New("this server has no version 2 cgroups")
}
