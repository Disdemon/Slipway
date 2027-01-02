package observe

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/guard"
	"github.com/Disdemon/DokForge/internal/links"
	"github.com/Disdemon/DokForge/internal/traffic"
)

// Runtime is the part of Docker the sampler reads.
type Runtime interface {
	Stats(ctx context.Context, containerID string) (docker.Stats, error)
	InspectContainer(ctx context.Context, id string) (docker.ContainerDetails, error)
}

// HostReader reads the machine's counters; Host does on Linux.
type HostReader interface {
	Read() (HostCounters, error)
}

// DefaultInterval is how often the sampler reads the counters.
const DefaultInterval = 10 * time.Second

// MaxPending is how many minutes the sampler keeps while dokd cannot be
// reached; older ones are dropped.
const MaxPending = 60

// Sampler reads the node's and its workloads' counters every Interval and
// sends one sample a minute: the averages over that minute.
type Sampler struct {
	Docker Runtime
	Host   HostReader
	// Workloads returns the workloads the node runs, by name, with their
	// serving container's ID.
	Workloads func() map[string]string
	// Traffic, if set, gives the requests counted in each minute up to one,
	// by the minute's start in Unix seconds and workload; each once.
	Traffic func(through int64) map[int64]map[string]*traffic.Counts
	// Links, if set, gives what addresses in the mesh sent each other since
	// it was last asked, and the node's own block of the mesh.
	Links func() (map[links.Pair]links.Count, netip.Prefix, error)
	// Send delivers samples to dokd.
	Send     func(ctx context.Context, req *agentv1.ReportMetricsRequest) error
	Interval time.Duration
	Log      *slog.Logger
	Now      func() time.Time

	mu      sync.Mutex
	prev    *reading
	minute  int64
	acc     *minuteAcc
	pending []*agentv1.MetricsSample
	// addresses are the workloads' containers of the last few minutes: one
	// that was replaced sent something in the minute it went.
	addresses map[netip.Addr]resident
}

// resident is who had an address, and when it was last seen there.
type resident struct {
	workload string
	at       time.Time
}

// reading is the raw counters at one moment.
type reading struct {
	at         time.Time
	host       HostCounters
	hostOK     bool
	containers map[string]containerReading // by workload
	addresses  map[netip.Addr]string       // to workload
}

type containerReading struct {
	id       string
	stats    docker.Stats
	restarts uint32
}

// minuteAcc sums the rates within one minute.
type minuteAcc struct {
	n         int
	node      sums
	workloads map[string]*workloadAcc
}

type workloadAcc struct {
	n int
	sums
}

// sums are the running totals of one minute's rates; totals and limits are
// the last seen.
type sums struct {
	cpu                 float64
	memUsed, memTotal   uint64
	diskUsed, diskTotal uint64
	rx, tx              uint64
	cpus                uint32
	restarts            uint32
}

func (s *Sampler) defaults() {
	if s.Interval == 0 {
		s.Interval = DefaultInterval
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.Now == nil {
		s.Now = time.Now
	}
}

// Run samples until ctx ends.
func (s *Sampler) Run(ctx context.Context) {
	s.defaults()
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	for {
		s.Sample(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sample reads the counters once. When a minute has passed since the last
// sample was sent, it sends the finished minutes.
func (s *Sampler) Sample(ctx context.Context) {
	s.defaults()
	r := s.read(ctx)

	s.mu.Lock()
	s.remember(r)
	minute := r.at.Truncate(time.Minute).Unix()
	if s.acc != nil && minute != s.minute {
		s.finish()
	}
	if s.prev != nil {
		if s.acc == nil {
			s.acc, s.minute = &minuteAcc{workloads: map[string]*workloadAcc{}}, minute
		}
		s.acc.add(s.prev, r)
	}
	s.prev = r
	send := len(s.pending) > 0
	s.mu.Unlock()
	if send {
		s.flush(ctx)
	}
}

func (s *Sampler) read(ctx context.Context) *reading {
	r := &reading{at: s.Now(), containers: map[string]containerReading{}, addresses: map[netip.Addr]string{}}
	if s.Host != nil {
		h, err := s.Host.Read()
		if err != nil {
			s.Log.Debug("read host counters", "err", err)
		} else {
			r.host, r.hostOK = h, true
		}
	}
	if s.Workloads == nil || s.Docker == nil {
		return r
	}
	for name, id := range s.Workloads() {
		if id == "" {
			continue
		}
		st, err := s.Docker.Stats(ctx, id)
		if err != nil {
			s.Log.Debug("read container stats", "workload", name, "err", err)
			continue
		}
		cr := containerReading{id: id, stats: st}
		if d, err := s.Docker.InspectContainer(ctx, id); err == nil {
			cr.restarts = uint32(max(d.RestartCount, 0))
			for _, n := range d.NetworkSettings.Networks {
				if a, err := netip.ParseAddr(n.IPAddress); err == nil {
					r.addresses[a] = name
				}
			}
			if d.Config.Labels[guard.LabelCeiling] != "" {
				cr.stats.MemoryLimit = 0 // Nobody set it: the app has no limit of its own.
			}
		}
		r.containers[name] = cr
	}
	return r
}

// add turns two readings into rates and adds them to the minute.
func (a *minuteAcc) add(prev, cur *reading) {
	secs := cur.at.Sub(prev.at).Seconds()
	if secs <= 0 {
		return
	}
	if prev.hostOK && cur.hostOK {
		a.n++
		n, p, c := &a.node, prev.host, cur.host
		if c.CPUTotal > p.CPUTotal {
			n.cpu += 100 * float64(delta(p.CPUBusy, c.CPUBusy)) / float64(c.CPUTotal-p.CPUTotal)
		}
		n.memUsed += c.MemoryUsed
		n.memTotal = c.MemoryTotal
		n.diskUsed, n.diskTotal = c.DiskUsed, c.DiskTotal
		n.rx += uint64(float64(delta(p.NetRx, c.NetRx)) / secs)
		n.tx += uint64(float64(delta(p.NetTx, c.NetTx)) / secs)
		n.cpus = uint32(max(c.CPUs, 0))
	}
	for name, c := range cur.containers {
		p, ok := prev.containers[name]
		if !ok || p.id != c.id {
			continue // a new container: rates start from the next reading
		}
		w := a.workloads[name]
		if w == nil {
			w = &workloadAcc{}
			a.workloads[name] = w
		}
		w.n++
		w.cpu += 100 * float64(delta(p.stats.CPUTotal, c.stats.CPUTotal)) / (secs * 1e9)
		w.memUsed += c.stats.MemoryUsed
		w.memTotal = c.stats.MemoryLimit
		if cur.hostOK && c.stats.MemoryLimit >= cur.host.MemoryTotal {
			w.memTotal = 0 // Docker reports the host's memory when there is no limit
		}
		w.rx += uint64(float64(delta(p.stats.NetRx, c.stats.NetRx)) / secs)
		w.tx += uint64(float64(delta(p.stats.NetTx, c.stats.NetTx)) / secs)
		w.restarts = c.restarts
	}
}

// delta is the growth of a counter; a counter that went back (a restart)
// counts as no growth.
func delta(a, b uint64) uint64 {
	if b < a {
		return 0
	}
	return b - a
}

// finish closes the minute: its averages join the samples to send. Call
// with s.mu held.
func (s *Sampler) finish() {
	a := s.acc
	s.acc = nil
	sample := &agentv1.MetricsSample{Time: s.minute}
	if a.n > 0 {
		n, k := a.node, uint64(a.n)
		sample.Node = &agentv1.NodeMetrics{
			CpuPercent: n.cpu / float64(a.n), MemoryUsed: n.memUsed / k, MemoryTotal: n.memTotal,
			DiskUsed: n.diskUsed, DiskTotal: n.diskTotal, NetRx: n.rx / k, NetTx: n.tx / k, Cpus: n.cpus,
		}
	}
	names := make([]string, 0, len(a.workloads))
	for name := range a.workloads {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w := a.workloads[name]
		k := uint64(w.n)
		sample.Workloads = append(sample.Workloads, &agentv1.WorkloadMetrics{
			Name: name, CpuPercent: w.cpu / float64(w.n), MemoryUsed: w.memUsed / k, MemoryLimit: w.memTotal,
			NetRx: w.rx / k, NetTx: w.tx / k, Restarts: w.restarts,
		})
	}
	s.pending = append(s.pending, s.addTraffic(sample)...)
	s.addLinks(sample)
	if sample.Node != nil || len(sample.Workloads) > 0 || len(sample.Traffic) > 0 || len(sample.Links) > 0 {
		s.pending = append(s.pending, sample)
	}
	if len(s.pending) > MaxPending {
		s.pending = s.pending[len(s.pending)-MaxPending:]
	}
}

// addTraffic gives a sample its minute's requests, and returns samples for
// the minutes before it that have some: those answered while the agent was
// being replaced.
func (s *Sampler) addTraffic(sample *agentv1.MetricsSample) []*agentv1.MetricsSample {
	if s.Traffic == nil {
		return nil
	}
	var extra []*agentv1.MetricsSample
	minutes := s.Traffic(sample.Time)
	for _, at := range slices.Sorted(maps.Keys(minutes)) {
		to := sample
		if at != sample.Time {
			to = &agentv1.MetricsSample{Time: at}
			extra = append(extra, to)
		}
		for _, name := range slices.Sorted(maps.Keys(minutes[at])) {
			to.Traffic = append(to.Traffic, &agentv1.WorkloadTraffic{Name: name, Counts: minutes[at][name].Proto()})
		}
	}
	return extra
}

// residence is how long an address still counts as a workload's after it was
// last seen there.
const residence = 3 * time.Minute

func (s *Sampler) remember(r *reading) {
	if s.addresses == nil {
		s.addresses = map[netip.Addr]resident{}
	}
	for a, name := range r.addresses {
		s.addresses[a] = resident{name, r.at}
	}
	maps.DeleteFunc(s.addresses, func(_ netip.Addr, w resident) bool { return r.at.Sub(w.at) > residence })
}

// addLinks gives a sample what the workloads sent each other. What others
// sent, such as the edge proxy and cron runs, is left out.
func (s *Sampler) addLinks(sample *agentv1.MetricsSample) {
	if s.Links == nil {
		return
	}
	counts, node, err := s.Links()
	if err != nil {
		sample.LinkCounting, sample.LinkError = agentv1.LinkCounting_LINK_COUNTING_FAILED, err.Error()
		return
	}
	sample.LinkCounting = agentv1.LinkCounting_LINK_COUNTING_ON
	type key struct{ from, to, address string }
	sums := map[key]links.Count{}
	for p, n := range counts {
		k := key{from: s.addresses[p.From].workload, to: s.addresses[p.To].workload}
		if k.from == "" || k.from == k.to {
			continue
		}
		if k.to == "" {
			if node.Contains(p.To) {
				continue
			}
			k.address = p.To.String()
		}
		was := sums[k]
		sums[k] = links.Count{Bytes: was.Bytes + n.Bytes, Opened: was.Opened + n.Opened}
	}
	for k, n := range sums {
		sample.Links = append(sample.Links, &agentv1.WorkloadLink{From: k.from, To: k.to, ToAddress: k.address, Bytes: n.Bytes, Opened: n.Opened})
	}
	slices.SortFunc(sample.Links, func(a, b *agentv1.WorkloadLink) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To), cmp.Compare(a.ToAddress, b.ToAddress))
	})
}

// flush sends the pending samples; they stay pending if that fails.
func (s *Sampler) flush(ctx context.Context) {
	if s.Send == nil {
		return
	}
	s.mu.Lock()
	batch := s.pending
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.Send(ctx, &agentv1.ReportMetricsRequest{Samples: batch}); err != nil {
		s.Log.Debug("send metrics", "err", err, "pending", len(batch))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Samples finished while sending stay.
	s.pending = s.pending[min(len(batch), len(s.pending)):]
}

// Pending returns how many minutes wait to be sent.
func (s *Sampler) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}
