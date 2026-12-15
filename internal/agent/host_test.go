package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func TestParseCPUInfo(t *testing.T) {
	body := `processor	: 0
model name	: Example CPU @ 2.40GHz
processor	: 1
model name	: Example CPU @ 2.40GHz
`
	model, cores := parseCPUInfo(body)
	if model != "Example CPU @ 2.40GHz" || cores != 2 {
		t.Fatalf("model=%q cores=%d", model, cores)
	}
}

func TestParseMemInfo(t *testing.T) {
	total, available := parseMemInfo("MemTotal: 16384 kB\nMemAvailable: 8192 kB\n")
	if total != 16<<20 || available != 8<<20 {
		t.Fatalf("total=%d available=%d", total, available)
	}
}

func TestParseProcStat(t *testing.T) {
	first := "cpu  100 0 100 800 0 0 0 0 0 0\n"
	sample, percent := parseProcStat(first, cpuSample{})
	if !sample.valid || percent != 0 {
		t.Fatalf("first sample = %+v %.2f", sample, percent)
	}
	second := "cpu  200 0 200 1400 0 0 0 0 0 0\n"
	sample, percent = parseProcStat(second, sample)
	if !sample.valid || percent < 24.9 || percent > 25.1 {
		t.Fatalf("second sample = %+v %.2f", sample, percent)
	}
}

func TestParseDynamicFormats(t *testing.T) {
	if got := parseLoadavg("1.25 0.80 0.40 1/100 1234"); got != 1.25 {
		t.Fatalf("loadavg = %v", got)
	}
	if got := parseLoadavg("{ 1.25 0.80 0.40 }"); got != 1.25 {
		t.Fatalf("darwin loadavg = %v", got)
	}
	top := "CPU usage: 5.26% user, 10.52% sys, 84.21% idle\n"
	if got := parseTopCPU(top); got < 15.7 || got > 15.9 {
		t.Fatalf("top cpu = %v", got)
	}
	vm := `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages active: 1000.
Pages wired down: 500.
Pages occupied by compressor: 500.
`
	if got := parseVMStat(vm, 16<<30); got != 2000*16384 {
		t.Fatalf("vm used = %d", got)
	}
}

func TestParseHardwareTypes(t *testing.T) {
	if got := parseSystemProfilerMemory("Memory:\n      Type: LPDDR5\n"); got != "LPDDR5" {
		t.Fatalf("system profiler = %q", got)
	}
	if got := parseDmidecodeMemory("Memory Device\n\tType: DDR4\n"); got != "DDR4" {
		t.Fatalf("dmidecode = %q", got)
	}
	diskType, total := parseDiskutil("   Solid State: Yes\n   Total Size: 500.3 GB (500277790720 Bytes)\n")
	if diskType != "ssd" || total != 500277790720 {
		t.Fatalf("diskutil = %q %d", diskType, total)
	}
	if got := parseRotational("0\n"); got != "ssd" {
		t.Fatalf("rotational 0 = %q", got)
	}
	if got := parseRotational("1\n"); got != "hdd" {
		t.Fatalf("rotational 1 = %q", got)
	}
}

func TestHostStatePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	state := HostState{AgentID: 42, AgentToken: "secret", Name: "box"}
	if err := SaveHostState(dir, state); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, hostStateFile))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %o", info.Mode().Perm())
	}
	loaded, err := LoadHostState(dir)
	if err != nil || loaded != state {
		t.Fatalf("loaded = %+v, %v", loaded, err)
	}
}

func TestHostStateRejectsIncompleteFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, hostStateFile), []byte(`{"agent_id":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHostState(dir); err == nil {
		t.Fatal("incomplete state accepted")
	}
}

func TestSanitizeAgentName(t *testing.T) {
	cases := map[string]string{
		"":                   "agent",
		"build box / one":    "build-box---one",
		"  --weird--  ":      "weird",
		"UPPER_case.example": "UPPER_case.example",
	}
	for input, want := range cases {
		if got := sanitizeAgentName(input); got != want {
			t.Errorf("sanitizeAgentName(%q) = %q, want %q", input, got, want)
		}
	}
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type hostConfigureCall struct {
	repositoryURL     string
	registrationToken string
	labels            string
}

type hostTestRunner struct {
	configured chan hostConfigureCall
	result     chan error
}

func (r *hostTestRunner) Configure(_ context.Context, repositoryURL, registrationToken, labels string) error {
	r.configured <- hostConfigureCall{repositoryURL, registrationToken, labels}
	return nil
}

func (r *hostTestRunner) Run(ctx context.Context) error {
	select {
	case err := <-r.result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestWebsocketURL(t *testing.T) {
	cases := map[string]string{
		"http://localhost:8080":  "ws://localhost:8080/api/v1/agents/stream",
		"https://ci.example.org": "wss://ci.example.org/api/v1/agents/stream",
	}
	for input, want := range cases {
		client := &HostClient{BaseURL: input}
		got, err := client.websocketURL()
		if err != nil || got != want {
			t.Errorf("websocketURL(%q) = %q, %v", input, got, err)
		}
	}
}
