package gcp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serviceAccountJSON(t *testing.T, tokenURL string) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	payload, _ := json.Marshal(map[string]string{
		"type":         "service_account",
		"client_email": "labic@demo.iam.gserviceaccount.com",
		"private_key":  string(keyPEM),
		"token_uri":    tokenURL,
	})
	return payload
}

func TestValidateAndCreateInstance(t *testing.T) {
	var creates int
	var body instanceRequest
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if strings.Count(r.Form.Get("assertion"), ".") != 2 {
			t.Errorf("assertion is not a JWT")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"gcp-token"}`))
	})
	mux.HandleFunc("GET /projects/demo/zones/us-central1-a/machineTypes/e2-standard-4", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gcp-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"name":"e2-standard-4"}`))
	})
	mux.HandleFunc("GET /projects/demo/global/images/labic-runner", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"name":"labic-runner"}`))
	})
	mux.HandleFunc("POST /projects/demo/zones/us-central1-a/instances", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gcp-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		creates++
		json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"name":"operation-1"}`))
	})
	mux.HandleFunc("DELETE /projects/demo/zones/us-central1-a/instances/labic-abc123", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	credentials := serviceAccountJSON(t, server.URL+"/token")
	client := New(server.URL, server.URL+"/token", server.Client())
	ctx := context.Background()

	if err := client.Validate(ctx, credentials, "demo", "us-central1-a", "e2-standard-4", "projects/demo/global/images/labic-runner"); err != nil {
		t.Fatalf("validate: %v", err)
	}
	operation, err := client.CreateInstance(ctx, credentials, Spec{
		Project:     "demo",
		Zone:        "us-central1-a",
		MachineType: "e2-standard-4",
		Image:       "projects/demo/global/images/labic-runner",
		Name:        "labic-abc123",
		Metadata:    map[string]string{"labic-url": "https://ci.example", "labic-machine-token": "secret"},
		Labels:      map[string]string{"managed-by": "labic"},
	})
	if err != nil || operation != "operation-1" {
		t.Fatalf("create = %q %v", operation, err)
	}
	if creates != 1 || body.MachineType != "zones/us-central1-a/machineTypes/e2-standard-4" {
		t.Fatalf("body = %+v", body)
	}
	if len(body.Metadata.Items) != 2 || body.Metadata.Items[1].Key != "labic-url" {
		t.Fatalf("metadata = %+v", body.Metadata.Items)
	}
	if body.Disks[0].InitializeParams.SourceImage != "projects/demo/global/images/labic-runner" {
		t.Fatalf("disk = %+v", body.Disks[0])
	}
	if err := client.DeleteInstance(ctx, credentials, "demo", "us-central1-a", "labic-abc123"); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

func TestStopAndStartInstance(t *testing.T) {
	var stops, starts int
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"gcp-token"}`))
	})
	mux.HandleFunc("POST /projects/demo/zones/us-central1-a/instances/labic-abc123/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gcp-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		stops++
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"name":"operation-1"}`))
	})
	mux.HandleFunc("POST /projects/demo/zones/us-central1-a/instances/labic-abc123/start", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gcp-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		starts++
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"name":"operation-2"}`))
	})
	mux.HandleFunc("POST /projects/demo/zones/us-central1-a/instances/denied/stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	mux.HandleFunc("POST /projects/demo/zones/us-central1-a/instances/denied/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	credentials := serviceAccountJSON(t, server.URL+"/token")
	client := New(server.URL, server.URL+"/token", server.Client())
	ctx := context.Background()

	if err := client.StopInstance(ctx, credentials, "demo", "us-central1-a", "labic-abc123"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := client.StartInstance(ctx, credentials, "demo", "us-central1-a", "labic-abc123"); err != nil {
		t.Fatalf("start: %v", err)
	}
	if stops != 1 || starts != 1 {
		t.Fatalf("stops = %d starts = %d", stops, starts)
	}
	if err := client.StopInstance(ctx, credentials, "demo", "us-central1-a", "denied"); err == nil {
		t.Fatal("stop error was not mapped")
	}
	if err := client.StartInstance(ctx, credentials, "demo", "us-central1-a", "denied"); err == nil {
		t.Fatal("start error was not mapped")
	}
}

func TestValidateRejectsBadInput(t *testing.T) {
	client := New("https://compute.example", "https://token.example", nil)
	if err := client.Validate(context.Background(), []byte(`{}`), "demo", "z", "t", "not-a-path"); err == nil {
		t.Fatal("bad image path must fail")
	}
	if err := client.Validate(context.Background(), []byte(`not json`), "demo", "z", "t", "projects/demo/global/images/x"); err == nil {
		t.Fatal("bad credentials must fail")
	}
}
