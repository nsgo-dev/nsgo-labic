package agent

import (
	"bufio"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// HostProfile is the hardware image an agent reports exactly once.
type HostProfile struct {
	Name             string `json:"name"`
	OS               string `json:"os"`
	Arch             string `json:"arch"`
	CPUModel         string `json:"cpu_model"`
	CPUCores         int    `json:"cpu_cores"`
	MemoryTotalBytes int64  `json:"memory_total_bytes"`
	MemoryType       string `json:"memory_type"`
	DiskType         string `json:"disk_type"`
	DiskTotalBytes   int64  `json:"disk_total_bytes"`
}

// HostMetrics is one resource sample. The platform keeps only the latest one.
type HostMetrics struct {
	CPUPercent      float64 `json:"cpu_percent"`
	Load1           float64 `json:"load1"`
	MemoryUsedBytes int64   `json:"memory_used_bytes"`
	DiskUsedBytes   int64   `json:"disk_used_bytes"`
}

type cpuSample struct {
	total uint64
	busy  uint64
	valid bool
}

// CollectHostProfile reads the static hardware image. Missing details stay
// "unknown" instead of being guessed.
func CollectHostProfile() HostProfile {
	hostname, _ := os.Hostname()
	profile := HostProfile{
		Name:       sanitizeAgentName(hostname),
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		CPUModel:   "unknown",
		CPUCores:   runtime.NumCPU(),
		MemoryType: "unknown",
		DiskType:   "unknown",
	}
	switch runtime.GOOS {
	case "linux":
		if body, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			model, cores := parseCPUInfo(string(body))
			if model != "" {
				profile.CPUModel = model
			}
			if cores > 0 {
				profile.CPUCores = cores
			}
		}
		if body, err := os.ReadFile("/proc/meminfo"); err == nil {
			if total, _ := parseMemInfo(string(body)); total > 0 {
				profile.MemoryTotalBytes = total
			}
		}
		if profile.MemoryTotalBytes == 0 {
			profile.MemoryTotalBytes = sysctlInt("hw.memsize")
		}
		if out, err := exec.Command("dmidecode", "-t", "memory").Output(); err == nil {
			profile.MemoryType = parseDmidecodeMemory(string(out))
		}
		if body, err := os.ReadFile("/proc/mounts"); err == nil {
			profile.DiskType = linuxDiskType(string(body))
		}
	case "darwin":
		if value := strings.TrimSpace(sysctl("machdep.cpu.brand_string")); value != "" {
			profile.CPUModel = value
		}
		profile.MemoryTotalBytes = sysctlInt("hw.memsize")
		if out, err := exec.Command("system_profiler", "SPMemoryDataType").Output(); err == nil {
			profile.MemoryType = parseSystemProfilerMemory(string(out))
		}
		if out, err := exec.Command("diskutil", "info", "/").Output(); err == nil {
			profile.DiskType, _ = parseDiskutil(string(out))
		}
	}
	if total, err := diskTotal("/"); err == nil {
		profile.DiskTotalBytes = total
	}
	return profile
}

// CollectHostMetrics samples the dynamic values. A previous CPU sample makes
// the percentage describe the interval since the last call.
func CollectHostMetrics(previous cpuSample) (HostMetrics, cpuSample) {
	metrics := HostMetrics{}
	var next cpuSample
	switch runtime.GOOS {
	case "linux":
		if body, err := os.ReadFile("/proc/stat"); err == nil {
			sample, percent := parseProcStat(string(body), previous)
			next = sample
			metrics.CPUPercent = percent
		}
		if body, err := os.ReadFile("/proc/meminfo"); err == nil {
			total, available := parseMemInfo(string(body))
			if total > 0 && available >= 0 && available <= total {
				metrics.MemoryUsedBytes = total - available
			}
		}
		if body, err := os.ReadFile("/proc/loadavg"); err == nil {
			metrics.Load1 = parseLoadavg(string(body))
		}
	case "darwin":
		if out, err := exec.Command("top", "-l", "1", "-n", "0").Output(); err == nil {
			metrics.CPUPercent = parseTopCPU(string(out))
		}
		if value := sysctl("vm.loadavg"); value != "" {
			metrics.Load1 = parseLoadavg(value)
		}
		if out, err := exec.Command("vm_stat").Output(); err == nil {
			metrics.MemoryUsedBytes = parseVMStat(string(out), sysctlInt("hw.memsize"))
		}
	}
	if total, used, err := diskUsage("/"); err == nil && total > 0 {
		metrics.DiskUsedBytes = used
	}
	return metrics, next
}

func sanitizeAgentName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "agent"
	}
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 40 {
			break
		}
	}
	name := strings.Trim(b.String(), "-._")
	if name == "" {
		return "agent"
	}
	return name
}

func sysctl(name string) string {
	out, err := exec.Command("sysctl", "-n", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func sysctlInt(name string) int64 {
	value := sysctl(name)
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return number
}

func diskTotal(path string) (int64, error) {
	total, _, err := diskUsage(path)
	return total, err
}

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

func parseCPUInfo(body string) (string, int) {
	model := ""
	cores := 0
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		line := scanner.Text()
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		switch strings.TrimSpace(key) {
		case "model name":
			if model == "" {
				model = strings.TrimSpace(value)
			}
		case "processor":
			if _, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
				cores++
			}
		case "Hardware":
			if model == "" {
				model = strings.TrimSpace(value)
			}
		}
	}
	return model, cores
}

func parseMemInfo(body string) (total, available int64) {
	available = -1
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total = value * 1024
		case "MemAvailable:":
			available = value * 1024
		}
	}
	return total, available
}

func parseProcStat(body string, previous cpuSample) (cpuSample, float64) {
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 5 || fields[0] != "cpu" {
			continue
		}
		values := make([]uint64, 0, len(fields)-1)
		for _, field := range fields[1:] {
			number, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return cpuSample{}, 0
			}
			values = append(values, number)
		}
		var total uint64
		for _, value := range values {
			total += value
		}
		idle := values[3]
		if len(values) > 4 {
			idle += values[4]
		}
		sample := cpuSample{total: total, busy: total - idle, valid: true}
		if !previous.valid || total <= previous.total {
			return sample, 0
		}
		deltaTotal := float64(total - previous.total)
		deltaBusy := float64(sample.busy - previous.busy)
		if deltaTotal <= 0 || deltaBusy < 0 {
			return sample, 0
		}
		return sample, clampPercent(deltaBusy / deltaTotal * 100)
	}
	return cpuSample{}, 0
}

func parseLoadavg(body string) float64 {
	body = strings.Trim(body, "{} \n\t")
	fields := strings.Fields(body)
	if len(fields) == 0 {
		return 0
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || value < 0 {
		return 0
	}
	return value
}

func parseTopCPU(body string) float64 {
	for _, line := range strings.Split(body, "\n") {
		if !strings.Contains(line, "CPU usage:") {
			continue
		}
		parts := strings.Split(line, ",")
		for _, part := range parts {
			if !strings.Contains(part, "idle") {
				continue
			}
			fields := strings.Fields(part)
			if len(fields) == 0 {
				continue
			}
			value := strings.TrimSuffix(fields[0], "%")
			idle, err := strconv.ParseFloat(value, 64)
			if err == nil {
				return clampPercent(100 - idle)
			}
		}
	}
	return 0
}

func parseVMStat(body string, totalBytes int64) int64 {
	pageSize := int64(4096)
	if index := strings.Index(body, "page size of "); index >= 0 {
		rest := body[index+len("page size of "):]
		fields := strings.Fields(rest)
		if len(fields) > 0 {
			if value, err := strconv.ParseInt(fields[0], 10, 64); err == nil && value > 0 {
				pageSize = value
			}
		}
	}
	pages := map[string]int64{}
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		key, value, found := strings.Cut(scanner.Text(), ":")
		if !found {
			continue
		}
		number := strings.TrimSuffix(strings.TrimSpace(value), ".")
		if parsed, err := strconv.ParseInt(number, 10, 64); err == nil {
			pages[strings.TrimSpace(key)] = parsed
		}
	}
	used := (pages["Pages active"] + pages["Pages wired down"] + pages["Pages occupied by compressor"]) * pageSize
	if used < 0 {
		return 0
	}
	if totalBytes > 0 && used > totalBytes {
		return totalBytes
	}
	return used
}

func parseSystemProfilerMemory(body string) string {
	for _, line := range strings.Split(body, "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found || strings.TrimSpace(key) != "Type" {
			continue
		}
		value = strings.TrimSpace(value)
		if value != "" && value != "Unknown" {
			return value
		}
	}
	return "unknown"
}

func parseDmidecodeMemory(body string) string {
	for _, line := range strings.Split(body, "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found || strings.TrimSpace(key) != "Type" {
			continue
		}
		value = strings.TrimSpace(value)
		if value != "" && value != "Unknown" && value != "Other" {
			return value
		}
	}
	return "unknown"
}

func parseDiskutil(body string) (string, int64) {
	diskType := "unknown"
	total := int64(0)
	for _, line := range strings.Split(body, "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch key {
		case "Solid State":
			if strings.HasPrefix(value, "Yes") {
				diskType = "ssd"
			} else if strings.HasPrefix(value, "No") {
				diskType = "hdd"
			}
		case "Total Size":
			if start := strings.LastIndex(value, "("); start >= 0 {
				value = value[start+1:]
			}
			fields := strings.Fields(value)
			if len(fields) > 0 {
				if parsed, err := strconv.ParseInt(fields[0], 10, 64); err == nil {
					total = parsed
				}
			}
		}
	}
	if diskType == "unknown" && strings.Contains(body, "NVMe") {
		diskType = "nvme"
	}
	return diskType, total
}

func linuxDiskType(mounts string) string {
	device := ""
	for _, line := range strings.Split(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "/" {
			device = fields[0]
			break
		}
	}
	if device == "" {
		return "unknown"
	}
	name := device[strings.LastIndex(device, "/")+1:]
	if strings.HasPrefix(name, "nvme") {
		return "nvme"
	}
	body, err := os.ReadFile("/sys/block/" + name + "/queue/rotational")
	if err != nil {
		return "unknown"
	}
	return parseRotational(string(body))
}

func parseRotational(body string) string {
	switch strings.TrimSpace(body) {
	case "0":
		return "ssd"
	case "1":
		return "hdd"
	}
	return "unknown"
}

func clampPercent(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}
