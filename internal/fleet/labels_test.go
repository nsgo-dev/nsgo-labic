package fleet

import (
	"strings"
	"testing"
)

func TestLabels(t *testing.T) {
	cases := []struct {
		name string
		os   string
		arch string
		mem  int64
		want string
	}{
		{"x86 eight gigabytes", "linux", "amd64", 8 << 30, "linux,x86,8g"},
		{"arm sixteen gigabytes", "linux", "arm64", 16 << 30, "linux,arm,16g"},
		{"twelve gigabytes floors to eight", "linux", "amd64", 12 << 30, "linux,x86,8g"},
		{"below the smallest bucket", "linux", "amd64", 3 << 30, "linux,x86"},
		{"unknown memory", "windows", "amd64", 0, "windows,x86"},
		{"macos label", "darwin", "arm64", 64 << 30, "macos,arm,64g"},
		{"other architecture", "linux", "riscv64", 8 << 30, "linux,riscv64,8g"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(Labels(tc.os, tc.arch, tc.mem), ",")
			if got != tc.want {
				t.Fatalf("labels = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMemoryBucketBoundaries(t *testing.T) {
	if got := MemoryBucket(4<<30 - 1); got != "" {
		t.Fatalf("bucket below 4 GiB = %q", got)
	}
	if got := MemoryBucket(4 << 30); got != "4g" {
		t.Fatalf("bucket at 4 GiB = %q", got)
	}
	if got := MemoryBucket(128 << 30); got != "128g" {
		t.Fatalf("bucket at 128 GiB = %q", got)
	}
	if got := MemoryBucket(512 << 30); got != "128g" {
		t.Fatalf("bucket above the largest = %q", got)
	}
}
