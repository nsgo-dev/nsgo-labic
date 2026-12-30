package buildrunner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// containerEvents is there in a container only: the root group of a machine has no such file.
const containerEvents = "/sys/fs/cgroup/memory.events"

// machineState describes the free disk space around dir and, on Linux, the free
// memory.
func machineState(dir string) string {
	const gb = 1 << 30
	parts := []string{}
	if free, total, err := diskSpace(dir); err == nil {
		parts = append(parts, fmt.Sprintf("%.1f of %.1f GiB disk free", float64(free)/gb, float64(total)/gb))
	}
	if total := kernelValue("/proc/meminfo", "MemTotal:"); total > 0 {
		parts = append(parts, fmt.Sprintf("%.1f of %.1f GiB memory free", float64(kernelValue("/proc/meminfo", "MemAvailable:"))/(gb>>10), float64(total)/(gb>>10)))
	}
	if len(parts) == 0 {
		return "unknown"
	}
	return strings.Join(parts, ", ")
}

// kernelValue reads the number after key from a file of Linux's with one key per
// line. It is 0 without the file or the key.
func kernelValue(path, key string) uint64 {
	data, _ := os.ReadFile(path)
	for line := range strings.Lines(string(data)) {
		if fields := strings.Fields(line); len(fields) > 1 && fields[0] == key {
			value, _ := strconv.ParseUint(fields[1], 10, 64)
			return value
		}
	}
	return 0
}

// sentBytes adds up what the network interfaces under dir have sent since the machine or container started. Only Linux has the files. Traffic to the machine itself does not count.
func sentBytes(dir string) int64 {
	files, _ := filepath.Glob(filepath.Join(dir, "*", "statistics", "tx_bytes"))
	total := int64(0)
	for _, file := range files {
		if filepath.Base(filepath.Dir(filepath.Dir(file))) == "lo" {
			continue
		}
		data, _ := os.ReadFile(file)
		sent, _ := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		total += sent
	}
	return total
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.1f s", d.Seconds()) }

// inContainer reports whether this is a Linux container, which shows the numbers of its machine as its own.
func inContainer() bool {
	_, err := os.Stat(containerEvents)
	return err == nil
}

// sinceBoot ends a line with the time since the machine started. It is empty where the runner did not get a new machine.
func sinceBoot() string {
	data, err := os.ReadFile("/proc/uptime")
	uptime, _, _ := strings.Cut(string(data), " ")
	up, parseErr := strconv.ParseFloat(uptime, 64)
	if err != nil || parseErr != nil || inContainer() {
		return ""
	}
	return fmt.Sprintf(", %.1f s after the machine started", up)
}

// memoryKills counts the processes that Linux has killed for lack of memory: in
// this container, or on the whole machine outside of one.
func memoryKills() uint64 {
	if inContainer() {
		return kernelValue(containerEvents, "oom_kill")
	}
	return kernelValue("/proc/vmstat", "oom_kill")
}

// nameShortage puts what the machine ran out of in front of err, because a full
// disk or a killed compiler otherwise ends as "exit status 1".
func nameShortage(err error, diskFull, memoryKill bool) error {
	switch {
	case err == nil:
		return nil
	case diskFull || errors.Is(err, syscall.ENOSPC):
		return fmt.Errorf("the build machine ran out of disk space: %w", err)
	case memoryKill:
		return fmt.Errorf("the build machine ran out of memory: %w", err)
	}
	return err
}
