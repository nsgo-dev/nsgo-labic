package agent

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeCollector struct {
	specs Specs
	usage Usage
}

func (f *fakeCollector) Specs() (Specs, error) { return f.specs, nil }
func (f *fakeCollector) Usage() (Usage, error) { return f.usage, nil }

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestMachineModeReportsInventoryOnce(t *testing.T) {
	cp := &fakeControlPlane{}
	collector := &fakeCollector{specs: Specs{
		OS: "linux", Arch: "arm64", CPUModel: "test cpu", CPUThreads: 8,
		MemBytes: 16 << 30, MemType: "ddr4", DiskBytes: 512 << 30, DiskType: "ssd",
	}}
	aget := newTestAgent(cp, &fakeRunner{}, &bytes.Buffer{})
	aget.Stats = collector

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- aget.RunMachine(ctx, "machine-token") }()
	waitFor(t, "the inventory report", func() bool {
		specs, _, _ := cp.reported()
		return len(specs) > 0
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run machine: %v", err)
	}
	specs, _, _ := cp.reported()
	if len(specs) != 1 {
		t.Fatalf("inventory reports = %d", len(specs))
	}
	if specs[0].Arch != "arm64" || specs[0].MemType != "ddr4" || specs[0].DiskType != "ssd" {
		t.Fatalf("inventory = %+v", specs[0])
	}
}

func TestMachineModeReportsUsageOnInterval(t *testing.T) {
	cp := &fakeControlPlane{}
	collector := &fakeCollector{usage: Usage{CPUPercent: 42, MemUsedBytes: 1 << 30, DiskUsedBytes: 2 << 30}}
	aget := newTestAgent(cp, &fakeRunner{}, &bytes.Buffer{})
	aget.Stats = collector
	aget.TelemetryEvery = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- aget.RunMachine(ctx, "machine-token") }()
	waitFor(t, "two usage reports", func() bool {
		_, usages, _ := cp.reported()
		return len(usages) >= 2
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run machine: %v", err)
	}
	_, usages, _ := cp.reported()
	if usages[0].CPUPercent != 42 || usages[0].MemUsedBytes != 1<<30 {
		t.Fatalf("usage = %+v", usages[0])
	}
}

func TestStreamReconnectsAfterDrop(t *testing.T) {
	cp := &fakeControlPlane{}
	var calls atomic.Int32
	var once sync.Once
	connected := make(chan struct{})
	cp.stream = func(ctx context.Context, _ func()) error {
		if calls.Add(1) == 1 {
			return errors.New("connection reset")
		}
		once.Do(func() { close(connected) })
		<-ctx.Done()
		return ctx.Err()
	}
	aget := newTestAgent(cp, &fakeRunner{}, &bytes.Buffer{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- aget.RunMachine(ctx, "machine-token") }()
	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("stream did not reconnect")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run machine: %v", err)
	}
	if _, _, streams := cp.reported(); streams < 2 {
		t.Fatalf("stream dials = %d", streams)
	}
}

func TestSystemCollectorReadsThisMachine(t *testing.T) {
	collector := &SystemCollector{Mount: "/"}
	specs, err := collector.Specs()
	if err != nil {
		t.Fatalf("specs: %v", err)
	}
	if specs.OS != runtime.GOOS || specs.Arch != runtime.GOARCH {
		t.Fatalf("os/arch = %q/%q", specs.OS, specs.Arch)
	}
	if specs.MemBytes <= 0 || specs.DiskBytes <= 0 {
		t.Fatalf("capacities = %d/%d", specs.MemBytes, specs.DiskBytes)
	}
	usage, err := collector.Usage()
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if usage.CPUPercent < 0 || usage.CPUPercent > 100 {
		t.Fatalf("cpu = %v", usage.CPUPercent)
	}
	if usage.MemUsedBytes <= 0 || usage.DiskUsedBytes <= 0 {
		t.Fatalf("used = %d/%d", usage.MemUsedBytes, usage.DiskUsedBytes)
	}
}

func TestSystemCollectorHonoursOverrides(t *testing.T) {
	collector := &SystemCollector{Mount: "/", MemTypeOverride: "ddr5", DiskTypeOverride: "ssd"}
	specs, err := collector.Specs()
	if err != nil {
		t.Fatalf("specs: %v", err)
	}
	if specs.MemType != "ddr5" || specs.DiskType != "ssd" {
		t.Fatalf("types = %q/%q", specs.MemType, specs.DiskType)
	}
}
