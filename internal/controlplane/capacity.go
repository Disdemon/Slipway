package controlplane

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/guard"
	"github.com/Disdemon/Slipway/internal/state"
)

// Limits next to real use: what a service used and a limit to suggest from
// it, and what a server's services may use of it together. See
// docs/adr/0059-sensible-limits.md.

const (
	// usageMinutes is how much a service must have been measured before
	// Slipway suggests a limit: most of a day, so a quiet night or an hour
	// after a deploy does not decide it.
	usageMinutes = 20 * 60
	// limitStep is what a suggested limit is rounded up to.
	limitStep = 64 << 20
)

// ServiceUsage is what a service used in the last days, and the limit that
// fits it. With replicas, it is that of the replica that used most.
type ServiceUsage struct {
	// Days is how far back it looks, and Minutes how much of that was
	// measured.
	Days          int     `json:"days"`
	Minutes       int     `json:"minutes"`
	MemoryNow     int64   `json:"memory_now"`
	MemoryAverage int64   `json:"memory_average"`
	MemoryPeak    int64   `json:"memory_peak"`
	CPUNow        float64 `json:"cpu_now"` // percent of one core
	CPUAverage    float64 `json:"cpu_average"`
	CPUPeak       float64 `json:"cpu_peak"`
	// SuggestedMemory is a memory limit to set, or 0 when the one it has
	// fits or it was not measured for long enough.
	SuggestedMemory int64 `json:"suggested_memory_bytes,omitempty"`
	// Advice says why, in a sentence.
	Advice string `json:"advice"`
}

// ServiceUsage returns what a service used and what limit fits it.
func (cp *ControlPlane) ServiceUsage(ctx context.Context, project, env, name string) (ServiceUsage, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return ServiceUsage{}, err
	}
	var names []string
	for _, p := range svc.Placements() {
		names = append(names, svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName())
	}
	now := cp.now()
	u, err := cp.store.WorkloadUsage(ctx, names, now.Add(-state.MetricsRetention))
	if err != nil {
		return ServiceUsage{}, err
	}
	out := ServiceUsage{Days: int(state.MetricsRetention / (24 * time.Hour)), Minutes: u.Minutes,
		MemoryAverage: u.MemoryAverage, MemoryPeak: u.MemoryPeak, CPUAverage: u.CPUAverage, CPUPeak: u.CPUPeak}
	// A stopped service uses nothing now, whatever it last used.
	if now.Sub(u.Newest) < 5*time.Minute {
		out.MemoryNow, out.CPUNow = u.MemoryNow, u.CPUNow
	}
	out.SuggestedMemory, out.Advice = adviseMemory(u, svc.Spec.MemoryBytes)
	return out, nil
}

// sizeText is a size without a needless ".0".
func sizeText(n int64) string { return strings.Replace(bytesText(n), ".0 ", " ", 1) }

// adviseMemory suggests a memory limit: one and a half times the most used.
func adviseMemory(u state.WorkloadUsage, limit int64) (int64, string) {
	switch {
	case u.Minutes == 0:
		return 0, "Not measured yet: its server sends what it uses once a minute."
	case u.Minutes < usageMinutes:
		return 0, "Slipway suggests a memory limit once it has measured about a day."
	}
	fits := (u.MemoryPeak*3/2 + limitStep - 1) / limitStep * limitStep
	fits = max(fits, limitStep)
	switch {
	case limit == 0:
		return fits, fmt.Sprintf("Suggested memory limit: %s, half as much again as the most it used.", sizeText(fits))
	case u.MemoryPeak > limit*9/10:
		return fits, fmt.Sprintf("It came close to its memory limit. Suggested: %s.", sizeText(fits))
	case limit > 2*fits:
		return fits, fmt.Sprintf("It uses far less than its memory limit. Suggested: %s.", sizeText(fits))
	}
	return 0, "Its memory limit fits what it uses."
}

// NodeCapacity is what a node has, and how much of it its services may use.
type NodeCapacity struct {
	CPUs        int   `json:"cpus"`
	MemoryTotal int64 `json:"memory_total"`
	MemoryUsed  int64 `json:"memory_used"`
	// CPUPercent is of all cores together, and the disk is Docker's.
	CPUPercent float64 `json:"cpu_percent"`
	DiskUsed   int64   `json:"disk_used"`
	DiskTotal  int64   `json:"disk_total"`
	// MemoryForApps is what is left for services once some is kept for the
	// system (docs/adr/0057-protecting-the-server.md).
	MemoryForApps  int64 `json:"memory_for_apps"`
	MemoryReserved int64 `json:"memory_reserved"`
	// MemoryLimits adds up the limits of the services that have one, and
	// Unlimited counts those that do not.
	MemoryLimits int64 `json:"memory_limits"`
	Services     int   `json:"services"`
	Unlimited    int   `json:"unlimited"`
	CPUReserved  int64 `json:"cpu_reserved_millis"`
	// Warning says that more is reserved than there is, and Note that the
	// limits allow more than there is, which is common and often fine.
	Warning string `json:"warning,omitempty"`
	Note    string `json:"note,omitempty"`
}

// nodeCapacity returns nil until the node has sent metrics.
func nodeCapacity(c state.NodeCapacity) *NodeCapacity {
	if c.MemoryTotal == 0 {
		return nil
	}
	out := &NodeCapacity{CPUs: c.CPUs, MemoryTotal: c.MemoryTotal, MemoryUsed: c.MemoryUsed, CPUPercent: c.CPUPercent,
		DiskUsed: c.DiskUsed, DiskTotal: c.DiskTotal, MemoryForApps: guard.Usable(c.MemoryTotal),
		MemoryReserved: c.MemoryReserved, MemoryLimits: c.MemoryLimits, Services: c.Services, Unlimited: c.Unlimited, CPUReserved: c.CPUReserved}
	switch {
	case c.MemoryReserved > out.MemoryForApps:
		out.Warning = fmt.Sprintf("Its services reserve %s of memory, but only %s is free for them: the rest is kept for the system. Reserve less, or move a service to another server.",
			sizeText(c.MemoryReserved), sizeText(out.MemoryForApps))
	case c.CPUs > 0 && c.CPUReserved > int64(c.CPUs)*1000:
		out.Warning = fmt.Sprintf("Its services reserve %g CPU cores, but it has %d. Reserve less, or move a service to another server.",
			float64(c.CPUReserved)/1000, c.CPUs)
	case c.MemoryLimits > out.MemoryForApps:
		out.Note = fmt.Sprintf("The memory limits add up to %s, and services may use %s together. That is fine as long as they do not all need it at once.",
			sizeText(c.MemoryLimits), sizeText(out.MemoryForApps))
	}
	return out
}

// InUse is what a service uses now. With replicas, it is that of the replica
// that uses most memory.
type InUse struct {
	Memory int64   `json:"memory"`
	CPU    float64 `json:"cpu"` // percent of one core
}

// inUse returns what each workload used in the newest minute.
func (cp *ControlPlane) inUse(ctx context.Context) (map[string]InUse, error) {
	samples, err := cp.store.RecentWorkloadSamples(ctx, cp.now().Add(-3*time.Minute))
	if err != nil {
		return nil, err
	}
	out := make(map[string]InUse, len(samples))
	for _, s := range samples { // oldest first
		out[s.Workload] = InUse{Memory: s.MemoryUsed, CPU: s.CPU}
	}
	return out, nil
}
