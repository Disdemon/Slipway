package observe

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// HostCounters are a machine's counters at one moment. CPU and network
// counters grow from boot; the sampler takes differences.
type HostCounters struct {
	// CPU time in clock ticks over all cores: busy, and in all.
	CPUBusy  uint64
	CPUTotal uint64
	CPUs     int
	// Memory in bytes; used leaves out what the kernel can reclaim.
	MemoryUsed  uint64
	MemoryTotal uint64
	DiskUsed    uint64
	DiskTotal   uint64
	// Bytes received and sent, leaving out loopback and Docker's bridges.
	NetRx uint64
	NetTx uint64
}

// Host reads a Linux machine's counters from /proc.
type Host struct {
	// Proc is the proc file system; empty means /proc.
	Proc string
	// Disks are the directories whose file system counts as the node's disk:
	// Docker's data directory, and where its images are. The fullest counts if
	// they are on different ones. None means /.
	Disks []string
}

// Read returns the counters now.
func (h Host) Read() (HostCounters, error) {
	proc := h.Proc
	if proc == "" {
		proc = "/proc"
	}
	var c HostCounters
	stat, err := os.ReadFile(filepath.Join(proc, "stat"))
	if err != nil {
		return c, err
	}
	if c.CPUBusy, c.CPUTotal, c.CPUs, err = parseStat(stat); err != nil {
		return c, err
	}
	meminfo, err := os.ReadFile(filepath.Join(proc, "meminfo"))
	if err != nil {
		return c, err
	}
	c.MemoryUsed, c.MemoryTotal = parseMeminfo(meminfo)
	if dev, err := os.ReadFile(filepath.Join(proc, "net", "dev")); err == nil {
		c.NetRx, c.NetTx = parseNetDev(dev)
	}
	disks := h.Disks
	if len(disks) == 0 {
		disks = []string{"/"}
	}
	c.DiskUsed, c.DiskTotal = fullest(diskUsage, disks)
	return c, nil
}

// fullest returns what usage says of the disk with the smallest part free.
func fullest(usage func(string) (used, total uint64), disks []string) (used, total uint64) {
	for _, d := range disks {
		u, t := usage(d)
		if t > 0 && (total == 0 || float64(u)/float64(t) > float64(used)/float64(total)) {
			used, total = u, t
		}
	}
	return used, total
}

// parseStat reads the total cpu line of /proc/stat: user nice system idle
// iowait irq softirq steal. Idle and iowait are not busy; guest time is
// already in user.
func parseStat(b []byte) (busy, total uint64, cpus int, err error) {
	found := false
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		fields := strings.Fields(string(line))
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		if fields[0] != "cpu" {
			cpus++
			continue
		}
		found = true
		for i, f := range fields[1:min(len(fields), 9)] {
			v, err := strconv.ParseUint(f, 10, 64)
			if err != nil {
				return 0, 0, 0, fmt.Errorf("/proc/stat: %w", err)
			}
			total += v
			if i != 3 && i != 4 { // idle, iowait
				busy += v
			}
		}
	}
	if !found {
		return 0, 0, 0, fmt.Errorf("/proc/stat has no cpu line")
	}
	return busy, total, cpus, nil
}

// parseMeminfo returns MemTotal - MemAvailable and MemTotal, in bytes.
func parseMeminfo(b []byte) (used, total uint64) {
	var avail uint64
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total = v * 1024
		case "MemAvailable:":
			avail = v * 1024
		}
	}
	if avail > total {
		avail = total
	}
	return total - avail, total
}

// parseNetDev sums received and sent bytes over the machine's interfaces,
// leaving out loopback and the bridges and veth pairs Docker makes: their
// traffic is the containers', already counted on the way out.
func parseNetDev(b []byte) (rx, tx uint64) {
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		name, rest, ok := strings.Cut(string(line), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "lo" || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "veth") {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		r, err1 := strconv.ParseUint(fields[0], 10, 64)
		t, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		rx += r
		tx += t
	}
	return rx, tx
}
