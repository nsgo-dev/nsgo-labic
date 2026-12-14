package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPostgresAgentFleet(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	user, err := st.UpsertUser(ctx, 90, "fleet", "Fleet", "")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := st.CreateMachine(ctx, user.ID, "fleet-box", "linux,x64", "fleet-token-hash", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	specs := MachineSpecs{
		OS: "linux", Arch: "arm64", CPUModel: "test cpu", CPUThreads: 8,
		MemBytes: 16 << 30, MemType: "ddr4", DiskBytes: 512 << 30, DiskType: "ssd", AgentVersion: "test",
	}
	if err := st.ReportMachineSpecs(ctx, machine.ID, specs, now); err != nil {
		t.Fatalf("report specs: %v", err)
	}
	if err := st.ReportMachineUsage(ctx, machine.ID, MachineUsage{CPUPercent: 12.5, MemUsedBytes: 1 << 30, DiskUsedBytes: 2 << 30}, now); err != nil {
		t.Fatalf("report usage: %v", err)
	}
	loaded, err := st.MachineByTokenHash(ctx, "fleet-token-hash")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Arch != "arm64" || loaded.MemBytes != 16<<30 || loaded.MemType != "ddr4" ||
		loaded.DiskType != "ssd" || loaded.CPUPercent != 12.5 || loaded.UsageReportedAt == nil {
		t.Fatalf("loaded machine = %+v", loaded)
	}

	group, err := st.CreateAgentGroup(ctx, user.ID, "builders")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAgentGroup(ctx, user.ID, "builders"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate group error = %v", err)
	}
	if err := st.AssignMachineGroup(ctx, user.ID, machine.ID, &group.ID); err != nil {
		t.Fatalf("assign group: %v", err)
	}
	groups, err := st.AgentGroupsByUser(ctx, user.ID)
	if err != nil || len(groups) != 1 || groups[0].Members != 1 {
		t.Fatalf("groups = %+v err = %v", groups, err)
	}
	machines, err := st.MachinesByUser(ctx, user.ID)
	if err != nil || len(machines) != 1 || machines[0].GroupName != "builders" || machines[0].GroupID == nil {
		t.Fatalf("machines = %+v err = %v", machines, err)
	}

	foreign, err := st.UpsertUser(ctx, 91, "other", "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	foreignGroup, err := st.CreateAgentGroup(ctx, foreign.ID, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AssignMachineGroup(ctx, user.ID, machine.ID, &foreignGroup.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign group error = %v", err)
	}

	if err := st.AssignMachineGroup(ctx, user.ID, machine.ID, nil); err != nil {
		t.Fatalf("clear group: %v", err)
	}
	if _, err := st.RevokeMachine(ctx, user.ID, machine.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := st.ReportMachineSpecs(ctx, machine.ID, specs, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked specs error = %v", err)
	}
}
