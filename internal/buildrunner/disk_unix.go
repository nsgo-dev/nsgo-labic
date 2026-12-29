//go:build linux || darwin

package buildrunner

import "syscall"

// diskSpace returns the free and total bytes of the file system that holds dir.
func diskSpace(dir string) (free, total uint64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), stat.Blocks * uint64(stat.Bsize), nil
}
