//go:build unix

package node

import "syscall"

// diskUsage returns free (available to unprivileged users) and total bytes
// of the file system holding path; zeros if unknown.
func diskUsage(path string) (free, total int64) {
	if path == "" {
		return 0, 0
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize)
}
