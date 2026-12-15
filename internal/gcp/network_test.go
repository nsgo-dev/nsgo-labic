package gcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateInstanceNetworkAndStatus(t *testing.T) {
	var body instanceRequest
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"access_token":"gcp-token"}`))
	})
	mux.HandleFunc("POST /projects/demo/zones/us-central1-a/instances", func(w http.ResponseWriter, r *http.Request) {
		var incoming instanceRequest
		json.NewDecoder(r.Body).Decode(&incoming)
		body = incoming
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"name":"labic-net1"}`))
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

	if _, err := client.CreateInstance(ctx, credentials, Spec{
		Project: "demo", Zone: "us-central1-a", MachineType: "e2-standard-4",
		Image: "projects/demo/global/images/runner", Name: "labic-net1",
		Network: "projects/demo/global/networks/custom", Subnet: "default",
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	nic := body.NetworkInterfaces[0]
	if nic.Network != "projects/demo/global/networks/custom" || nic.Subnetwork != "regions/us-central1/subnetworks/default" {
		t.Fatalf("network interface = %+v", nic)
	}
	if _, err := client.CreateInstance(ctx, credentials, Spec{
		Project: "demo", Zone: "us-central1-a", MachineType: "e2-standard-4",
		Image: "projects/demo/global/images/runner", Name: "labic-net2",
	}); err != nil {
		t.Fatalf("default create: %v", err)
	}
	nic = body.NetworkInterfaces[0]
	if nic.Network != "global/networks/default" || nic.Subnetwork != "" {
		t.Fatalf("default network interface = %+v", nic)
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
