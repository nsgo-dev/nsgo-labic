package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestStoreVerified(t *testing.T) {
	dir := t.TempDir()
	data := []byte("signed artifact")
	p := cloudapi.Package{Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	for _, raw := range [][]byte{data[:5], bytes.Repeat([]byte{0}, len(data)), append(bytes.Clone(data), 0)} {
		if _, err := storeVerified(dir, ".ipa", bytes.NewReader(raw), p); err == nil {
			t.Fatal("invalid package saved")
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
			t.Fatal("partial file left behind")
		}
	}
	file, err := storeVerified(dir, ".ipa", bytes.NewReader(data), p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(got, data) || filepath.Ext(file) != ".ipa" {
		t.Fatal("missing artifact")
	}
}

func TestApprovalNeeded(t *testing.T) {
	b := cloudapi.BuildDetail{Build: cloudapi.Build{ID: "7", Status: cloudapi.BuildAwaitingApproval}}
	if got, want := approvalNeeded(b), "Build 7 waits until an owner or admin approves it: https://cloud.nsgo.dev/builds/7"; got != want {
		t.Errorf("waiting = %q, want %q", got, want)
	}
	if b.Status = cloudapi.BuildQueued; approvalNeeded(b) != "" {
		t.Error("a queued build asks for an approval")
	}
}
