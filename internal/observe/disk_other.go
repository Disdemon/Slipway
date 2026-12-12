//go:build !linux

package observe

// DiskUsage is only implemented on Linux, where nodes run.
func DiskUsage(path string) (used, total uint64) { return diskUsage(path) }

// diskUsage is only implemented on Linux, where nodes run.
func diskUsage(string) (used, total uint64) { return 0, 0 }
