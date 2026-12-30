package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestWriteCosts(t *testing.T) {
	const gib = 1 << 30
	out := &strings.Builder{}
	writeCosts(out, "2026-12", unitPrices{machineHour: 0.15, storedGiB: 0.03, sentGiB: 0.10, servedGiB: 0.12, linkedGiB: 0},
		[]store.BuildCost{
			{WorkspaceID: 1, Workspace: "alice", Target: "linux_x64", Builds: 4, Machine: 2 * time.Hour, StoredGiBDays: 10, Sent: 5 * gib},
			{WorkspaceID: 2, Workspace: "acme", Plan: "team", Target: "linux_x64", Builds: 10, Machine: 20 * time.Hour},
			{WorkspaceID: 2, Workspace: "acme", Plan: "team", Target: "windows_x64", Builds: 1, Machine: time.Hour},
		},
		[]store.DownloadCost{
			{WorkspaceID: 2, Workspace: "acme", Plan: "team", Served: 10 * gib, Linked: 3 * gib},
			{WorkspaceID: 3, Workspace: "old", Plan: "starter", Linked: gib / 2},
		})
	want := []string{
		"plan\tbuilds\tmachine_hours\tstored_gib_days\tsent_gib\tserved_gib\tlinked_gib\tusd",
		"team\t11\t21.00\t0.00\t0.00\t10.00\t3.00\t4.35",
		"free\t4\t2.00\t10.00\t5.00\t0.00\t0.00\t0.81",
		"starter\t0\t0.00\t0.00\t0.00\t0.00\t0.50\t0.00",
		"",
		"target\tbuilds\tmachine_hours\tstored_gib_days\tsent_gib\tserved_gib\tlinked_gib\tusd",
		"linux_x64\t14\t22.00\t10.00\t5.00\t0.00\t0.00\t3.81",
		"windows_x64\t1\t1.00\t0.00\t0.00\t0.00\t0.00\t0.15",
		"",
		"workspace\tbuilds\tmachine_hours\tstored_gib_days\tsent_gib\tserved_gib\tlinked_gib\tusd",
		"2 acme\t11\t21.00\t0.00\t0.00\t10.00\t3.00\t4.35",
		"1 alice\t4\t2.00\t10.00\t5.00\t0.00\t0.00\t0.81",
		"3 old\t0\t0.00\t0.00\t0.00\t0.00\t0.50\t0.00",
		"",
		"\tbuilds\tmachine_hours\tstored_gib_days\tsent_gib\tserved_gib\tlinked_gib\tusd",
		"total\t15\t23.00\t10.00\t5.00\t10.00\t3.50\t5.16",
	}
	_, got, _ := strings.Cut(out.String(), "\n\n")
	if got != strings.Join(want, "\n")+"\n" {
		t.Fatalf("costs:\n%s", out)
	}
}
