package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPControlPlane(t *testing.T) {
	var enrolled bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/enroll", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"token"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if body.Token != "enroll-me" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		enrolled = true
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"runner_id":9,"agent_token":"a","registration_token":"r","repository":"acme/one","repository_url":"https://github.com/acme/one","label":"labic-linux-x64","expires_at":"2026-12-13T00:00:00Z"}`))
	})
	mux.HandleFunc("POST /api/v1/runners/9/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer a" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body struct {
			State string `json:"state"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if body.State != "running" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	cp := &HTTPControlPlane{BaseURL: server.URL, Client: server.Client()}
	enrollment, err := cp.Enroll(context.Background(), "enroll-me")
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if !enrolled || enrollment.RunnerID != 9 || enrollment.Label != "labic-linux-x64" {
		t.Fatalf("enrollment = %+v", enrollment)
	}
	if err := cp.Heartbeat(context.Background(), 9, "a", "running"); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if err := cp.Heartbeat(context.Background(), 9, "wrong", "running"); err == nil {
		t.Fatal("wrong token must fail")
	}
	if _, err := cp.Enroll(context.Background(), "bad"); err == nil {
		t.Fatal("bad token must fail")
	}
}

func TestHTTPMachineMode(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/machines/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer machine" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/v1/machines/jobs", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer machine" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"runner_id":4,"agent_token":"a","registration_token":"r","repository":"acme/one","repository_url":"https://github.com/acme/one","label":"labic-linux-x64"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	cp := &HTTPControlPlane{BaseURL: server.URL, Client: server.Client()}
	if err := cp.MachineHeartbeat(context.Background(), "machine"); err != nil {
		t.Fatalf("machine heartbeat: %v", err)
	}
	job, ok, err := cp.ClaimJob(context.Background(), "machine")
	if err != nil || !ok || job.RunnerID != 4 {
		t.Fatalf("claim = %+v %v %v", job, ok, err)
	}
	if _, ok, err := cp.ClaimJob(context.Background(), "wrong"); err == nil || ok {
		t.Fatal("wrong machine token must fail")
	}
}
