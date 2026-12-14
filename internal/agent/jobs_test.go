package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunnerJobLogMarkers(t *testing.T) {
	started, ok := runnerJobStarted("2026-01-01T00:00:00Z Running job: build")
	if !ok || started != "build" {
		t.Fatalf("started = %q %v", started, ok)
	}
	if _, ok := runnerJobStarted("no job line"); ok {
		t.Fatal("plain line matched a job start")
	}
	for line, want := range map[string]string{
		"Job build completed with result: Succeeded": "success",
		"Job build completed with result: Failed":    "failed",
		"Job build completed with result: Cancelled": "cancelled",
	} {
		result, ok := runnerJobFinished(line)
		if !ok || result != want {
			t.Fatalf("%q = %q %v", line, result, ok)
		}
	}
	if _, ok := runnerJobFinished("Job build started"); ok {
		t.Fatal("start line matched a completion")
	}
}

func TestHostRunnerOfferCapacity(t *testing.T) {
	host := &HostRunner{
		StateDir:  t.TempDir(),
		RunnerDir: t.TempDir(),
		MaxJobs:   1,
	}
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	first := JobOffer{JobID: 1, Repository: "acme/one", Labels: []string{"self-hosted"}}
	if ok, reason := host.acceptOffer(first); !ok {
		t.Fatalf("first offer rejected: %s", reason)
	}
	second := JobOffer{JobID: 2, Repository: "acme/one", Labels: []string{"self-hosted"}}
	if ok, reason := host.acceptOffer(second); ok || reason == "" {
		t.Fatalf("second offer = %v %q, want busy", ok, reason)
	}
	host.withdrawOffer(first.JobID)
	if ok, reason := host.acceptOffer(second); !ok {
		t.Fatalf("offer after withdraw rejected: %s", reason)
	}
	host.withdrawOffer(second.JobID)
}

func TestHostRunnerBindsSlotsToRepositories(t *testing.T) {
	host := &HostRunner{
		StateDir:  t.TempDir(),
		RunnerDir: t.TempDir(),
		MaxJobs:   2,
	}
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	first := JobOffer{JobID: 1, Repository: "acme/one", Labels: []string{"self-hosted"}}
	second := JobOffer{JobID: 2, Repository: "acme/two", Labels: []string{"self-hosted"}}
	third := JobOffer{JobID: 3, Repository: "acme/three", Labels: []string{"self-hosted"}}
	if ok, reason := host.acceptOffer(first); !ok {
		t.Fatalf("first offer rejected: %s", reason)
	}
	if ok, reason := host.acceptOffer(second); !ok {
		t.Fatalf("second offer rejected: %s", reason)
	}
	if ok, reason := host.acceptOffer(third); ok || reason == "" {
		t.Fatalf("third offer = %v %q, want no slot", ok, reason)
	}
	if host.jobSlots[0].Key == host.jobSlots[1].Key {
		t.Fatalf("slots share a key: %+v", host.jobSlots)
	}
}

func TestHostRunnerRejectsUnservedLabels(t *testing.T) {
	host := &HostRunner{
		StateDir:  t.TempDir(),
		RunnerDir: t.TempDir(),
		MaxJobs:   1,
		Labels:    []string{"labic-linux-x64"},
	}
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	offer := JobOffer{JobID: 1, Repository: "acme/one", Labels: []string{"self-hosted", "gpu"}}
	if ok, reason := host.acceptOffer(offer); ok || reason == "" {
		t.Fatalf("offer with an unserved label = %v %q", ok, reason)
	}
	offer.Labels = []string{"self-hosted", "labic-linux-x64"}
	if ok, reason := host.acceptOffer(offer); !ok {
		t.Fatalf("served offer rejected: %s", reason)
	}
}

func TestHostRunnerRejectsWithoutRunnerDir(t *testing.T) {
	host := &HostRunner{StateDir: t.TempDir(), MaxJobs: 1}
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	if ok, reason := host.acceptOffer(JobOffer{JobID: 1, Repository: "acme/one"}); ok || reason == "" {
		t.Fatalf("offer without runner dir = %v %q", ok, reason)
	}
}

func TestReadRunnerLogLinesResetsForNewFile(t *testing.T) {
	dir := t.TempDir()
	diag := filepath.Join(dir, "_diag")
	if err := os.MkdirAll(diag, 0o755); err != nil {
		t.Fatal(err)
	}
	firstPath := filepath.Join(diag, "Runner_01.log")
	if err := os.WriteFile(firstPath, []byte("first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var offset int64
	var partial, current string
	lines := readRunnerLogLines(dir, &offset, &partial, &current)
	if len(lines) != 1 || lines[0] != "first" {
		t.Fatalf("first lines = %+v", lines)
	}
	if err := os.WriteFile(filepath.Join(diag, "Runner_02.log"), []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines = readRunnerLogLines(dir, &offset, &partial, &current)
	if len(lines) != 1 || lines[0] != "second" {
		t.Fatalf("second lines = %+v", lines)
	}
	if offset != int64(len("second\n")) {
		t.Fatalf("offset = %d", offset)
	}
}

func TestRunnerLogCursorSkipsPreviousCompletion(t *testing.T) {
	dir := t.TempDir()
	diag := filepath.Join(dir, "_diag")
	if err := os.MkdirAll(diag, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(diag, "Runner_01.log")
	old := "Running job: old\nJob old completed with result: Succeeded\n"
	if err := os.WriteFile(logPath, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	host := &HostRunner{}
	cursor := host.runnerLogCursor(dir)
	if cursor.offset != int64(len(old)) {
		t.Fatalf("cursor offset = %d, want %d", cursor.offset, len(old))
	}
	appendText := "Running job: build\nJob build completed with result: Failed\n"
	handle, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handle.WriteString(appendText); err != nil {
		t.Fatal(err)
	}
	handle.Close()
	lines := readRunnerLogLines(dir, &cursor.offset, &cursor.partial, &cursor.path)
	if len(lines) != 2 || lines[0] != "Running job: build" || lines[1] != "Job build completed with result: Failed" {
		t.Fatalf("new lines = %+v", lines)
	}
}

func TestRunnerSlotStatePersists(t *testing.T) {
	stateDir := t.TempDir()
	first := &HostRunner{StateDir: stateDir, RunnerDir: t.TempDir(), MaxJobs: 1}
	if err := first.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	if ok, reason := first.acceptOffer(JobOffer{
		JobID: 1, Repository: "acme/one", Labels: []string{"self-hosted"},
	}); !ok {
		t.Fatalf("offer rejected: %s", reason)
	}
	if err := first.saveSlotsLocked(); err != nil {
		t.Fatal(err)
	}
	second := &HostRunner{StateDir: stateDir, RunnerDir: first.RunnerDir, MaxJobs: 1}
	if err := second.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	if second.jobSlots[0].Key != "acme/one|self-hosted" {
		t.Fatalf("slot key = %q", second.jobSlots[0].Key)
	}
	if second.jobSlots[0].Name != "labic-7-1" {
		t.Fatalf("slot name = %q", second.jobSlots[0].Name)
	}
}

func TestJobEventKeysAreStable(t *testing.T) {
	if got := jobEventKey(42, "finished"); got != "42:finished" {
		t.Fatalf("event key = %q", got)
	}
}
