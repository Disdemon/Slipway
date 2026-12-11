package docker

import (
	"context"
	"net/http"
	"net/url"
)

// Stats are a container's resource counters at one moment. CPU and network
// counters grow from the container's start; the caller takes differences.
type Stats struct {
	// CPU time used, in nanoseconds, over all cores.
	CPUTotal uint64
	// Memory in use, not counting page cache the kernel can drop, and the
	// limit Docker reports: the host's memory when the container has none.
	MemoryUsed  uint64
	MemoryLimit uint64
	// Bytes received and sent over all the container's interfaces.
	NetRx uint64
	NetTx uint64
}

type statsJSON struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
}

// Stats returns a container's counters now, without waiting for a second
// reading.
func (c *Client) Stats(ctx context.Context, containerID string) (Stats, error) {
	var raw statsJSON
	q := url.Values{"stream": {"false"}, "one-shot": {"true"}}
	if err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(containerID)+"/stats", q, nil, &raw); err != nil {
		return Stats{}, err
	}
	return raw.stats(), nil
}

func (raw statsJSON) stats() Stats {
	s := Stats{
		CPUTotal:    raw.CPUStats.CPUUsage.TotalUsage,
		MemoryUsed:  raw.MemoryStats.Usage,
		MemoryLimit: raw.MemoryStats.Limit,
	}
	// Page cache counts as usage but the kernel reclaims it under pressure:
	// cgroup v2 reports it as inactive_file, v1 as total_inactive_file.
	cache := raw.MemoryStats.Stats["inactive_file"]
	if v, ok := raw.MemoryStats.Stats["total_inactive_file"]; ok {
		cache = v
	}
	if cache < s.MemoryUsed {
		s.MemoryUsed -= cache
	}
	for _, n := range raw.Networks {
		s.NetRx += n.RxBytes
		s.NetTx += n.TxBytes
	}
	return s
}
