//go:build windows

package agent

import (
	"os"
	"syscall"
	"unsafe"
)

var getDiskFreeSpaceEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

func diskUsage(path string) (int64, int64, error) {
	if path == "" || path == "/" {
		drive := os.Getenv("SystemDrive")
		if drive == "" {
			drive = "C:"
		}
		path = drive + `\`
	}
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var available, total, totalFree uint64
	result, _, callErr := getDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&available)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if result == 0 {
		return 0, 0, callErr
	}
	used := int64(total) - int64(totalFree)
	if used < 0 {
		used = 0
	}
	return int64(total), used, nil
}
