//go:build !windows

package agent

import "syscall"

func diskUsage(path string) (int64, int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, err
	}
	blockSize := int64(stat.Bsize)
	total := int64(stat.Blocks) * blockSize
	available := int64(stat.Bavail) * blockSize
	if available < 0 {
		available = 0
	}
	return total, total - available, nil
}
