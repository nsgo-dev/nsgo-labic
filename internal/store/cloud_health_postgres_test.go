package store

import (
	"context"
	"testing"
	"time"
)

func TestPostgresCloudNetworkAndHealth(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	user, _ := st.UpsertUser(ctx, 850, "clouduser", "Cloud", "")
	account, err := st.CreateCloudAccount(ctx, user.ID, "gcp-custom", "demo", "us-central1-a",
		"e2-standard-4", "projects/demo/global/images/runner",
		"projects/demo/global/networks/custom", "default", []byte("cipher"), now)
	if err != nil {
		t.Fatal(err)
	}
	loaded, ciphertext, err := st.CloudAccountCredentials(ctx, user.ID, account.ID)
	if err != nil || string(ciphertext) != "cipher" || loaded.Network != "projects/demo/global/networks/custom" || loaded.Subnet != "default" {
		t.Fatalf("credentials account = %+v err = %v", loaded, err)
	}
	placeholder, err := st.CreateCloudAgentPlaceholder(ctx, user.ID, account.ID, "labic-h1", "labic-linux-x64", 1)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := st.UnenrolledCloudAgents(ctx, now.Add(11*time.Minute))
	if err != nil || len(pending) != 1 || pending[0].ID != placeholder.ID {
		t.Fatalf("pending = %+v err = %v", pending, err)
	}
	if err := st.SetAgentProvisionError(ctx, placeholder.ID, "instance is terminated"); err != nil {
		t.Fatal(err)
	}
	record, _ := st.AgentRecord(ctx, placeholder.ID)
	if record.ProvisionError != "instance is terminated" {
		t.Fatalf("provision error = %q", record.ProvisionError)
	}
	if pending, _ := st.UnenrolledCloudAgents(ctx, now.Add(11*time.Minute)); len(pending) != 0 {
		t.Fatalf("marked agent still pending: %+v", pending)
	}
	claimed, err := st.ClaimCloudAgent(ctx, account.ID, "labic-h1", Agent{
		Source: "cloud", Name: "host", OS: "linux", Arch: "x64", Labels: "labic-linux-x64", MaxJobs: 1,
	}, "agent-hash-health")
	if err != nil || claimed.ProvisionError != "" {
		t.Fatalf("claimed = %+v err = %v", claimed, err)
	}
}
