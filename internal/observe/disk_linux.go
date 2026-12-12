package observe

import "syscall"

// DiskUsage returns the bytes used and in all on the file system holding
// path, or zeros if it cannot be read.
func DiskUsage(path string) (used, total uint64) { return diskUsage(path) }

// diskUsage returns the bytes used and in all on the file system holding
// path, or zeros if it cannot be read.
func diskUsage(path string) (used, total uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	bsize := uint64(st.Bsize)
	total = st.Blocks * bsize
	// Free for everyone, not just root, as df counts it.
	used = total - st.Bfree*bsize
	return used, total
}
