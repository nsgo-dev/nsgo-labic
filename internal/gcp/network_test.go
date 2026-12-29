package gcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateInstanceNetworkAndStatus(t *testing.T) {
	var body struct {
		NetworkInterfaces []map[string]any `json:"networkInterfaces"`
		Disks             []struct {
			InitializeParams map[string]any `json:"initializeParams"`
		} `json:"disks"`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"access_token":"gcp-token"}`))
	})
	mux.HandleFunc("POST /projects/demo/zones/us-central1-a/instances", func(w http.ResponseWriter, r *http.Request) {
		body.NetworkInterfaces, body.Disks = nil, nil
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{"name":"operation-1"}`))
	})
	mux.HandleFunc("GET /projects/demo/zones/us-central1-a/instances/labic-net1", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gcp-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"status":"RUNNING"}`))
	})
	mux.HandleFunc("GET /projects/demo/zones/us-central1-a/instances/missing", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	credentials := serviceAccountJSON(t, server.URL+"/token")
	client := New(server.URL, server.URL+"/token", server.Client())
	ctx := context.Background()

	if operation, err := client.CreateInstance(ctx, credentials, Spec{
		Project: "demo", Zone: "us-central1-a", MachineType: "e2-standard-4",
		Image: "projects/demo/global/images/runner", Name: "labic-net1",
		Network: "projects/demo/global/networks/custom", Subnet: "default",
		DiskGB: 60, DiskType: "pd-balanced",
	}); err != nil || operation != "operation-1" {
		t.Fatalf("create = %q, %v", operation, err)
	}
	nic := body.NetworkInterfaces[0]
	if nic["network"] != "projects/demo/global/networks/custom" || nic["subnetwork"] != "regions/us-central1/subnetworks/default" {
		t.Fatalf("network interface = %+v", nic)
	}
	if _, public := nic["accessConfigs"]; public {
		t.Fatalf("the machine got a public address: %+v", nic)
	}
	// The API encodes 64-bit numbers as strings.
	if disk := body.Disks[0].InitializeParams; disk["diskSizeGb"] != "60" || disk["diskType"] != "zones/us-central1-a/diskTypes/pd-balanced" {
		t.Fatalf("disk = %+v", disk)
	}
	if _, err := client.CreateInstance(ctx, credentials, Spec{
		Project: "demo", Zone: "us-central1-a", MachineType: "e2-standard-4",
		Image: "projects/demo/global/images/runner", Name: "labic-net2",
		PublicAddress: true,
	}); err != nil {
		t.Fatalf("default create: %v", err)
	}
	nic = body.NetworkInterfaces[0]
	if nic["network"] != "global/networks/default" || nic["subnetwork"] != nil || nic["accessConfigs"] == nil {
		t.Fatalf("default network interface = %+v", nic)
	}
	if disk := body.Disks[0].InitializeParams; len(disk) != 1 {
		t.Fatalf("default disk = %+v", disk)
	}
	status, err := client.GetInstanceStatus(ctx, credentials, "demo", "us-central1-a", "labic-net1")
	if err != nil || status != "RUNNING" {
		t.Fatalf("status = %q err = %v", status, err)
	}
	status, err = client.GetInstanceStatus(ctx, credentials, "demo", "us-central1-a", "missing")
	if err != nil || status != "NOT_FOUND" {
		t.Fatalf("missing status = %q err = %v", status, err)
	}
}
