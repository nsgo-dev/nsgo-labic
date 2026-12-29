package githubclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func jitClient(t *testing.T, routes map[string]http.HandlerFunc) *HTTPClient {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/42/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`))
	})
	for route, handler := range routes {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer ghs_x" {
				t.Errorf("%s: authorization = %q", route, r.Header.Get("Authorization"))
			}
			handler(w, r)
		})
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return New(1, "id", "secret", "labic", server.URL, server.URL+"/login/oauth", testKey(t), server.Client())
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestJITRunner(t *testing.T) {
	var body struct {
		Name   string   `json:"name"`
		Group  int64    `json:"runner_group_id"`
		Labels []string `json:"labels"`
	}
	client := jitClient(t, map[string]http.HandlerFunc{
		"POST /repos/acme/app/actions/runners/generate-jitconfig": func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			answer(http.StatusCreated, `{"runner":{"id":7},"encoded_jit_config":"abc="}`)(w, r)
		},
	})
	runner, err := client.JITRunner(context.Background(), 42, "acme", "app", "labic-job-1", []string{"self-hosted", "labic-linux"})
	if err != nil || runner != (JITRunner{ID: 7, Config: "abc="}) {
		t.Fatalf("runner = %+v, %v", runner, err)
	}
	if body.Name != "labic-job-1" || body.Group != 1 || !slices.Equal(body.Labels, []string{"self-hosted", "labic-linux"}) {
		t.Fatalf("body = %+v", body)
	}
}

func TestJITRunnerErrorDoesNotRepeatTheAnswer(t *testing.T) {
	client := jitClient(t, map[string]http.HandlerFunc{
		"POST /repos/acme/app/actions/runners/generate-jitconfig": answer(http.StatusForbidden, `{"message":"private detail"}`),
	})
	_, err := client.JITRunner(context.Background(), 42, "acme", "app", "a", nil)
	if err == nil || !strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), "private detail") {
		t.Fatalf("error = %v", err)
	}
}

func TestRunnerPackage(t *testing.T) {
	client := jitClient(t, map[string]http.HandlerFunc{
		"GET /repos/acme/app/actions/runners/downloads": answer(http.StatusOK, `[
			{"os":"linux","architecture":"arm64","download_url":"https://x.test/arm","sha256_checksum":"aa"},
			{"os":"win","architecture":"x64","download_url":"https://x.test/win","sha256_checksum":"bb"}]`),
	})
	got, err := client.RunnerPackage(context.Background(), 42, "acme", "app", "windows", "x64")
	if err != nil || got != (RunnerPackage{URL: "https://x.test/win", SHA256: "bb"}) {
		t.Fatalf("windows = %+v, %v", got, err)
	}
	if _, err := client.RunnerPackage(context.Background(), 42, "acme", "app", "linux", "x64"); err == nil {
		t.Fatal("GitHub offers no such package here")
	}
}

func TestRunnerAndJobStatus(t *testing.T) {
	client := jitClient(t, map[string]http.HandlerFunc{
		"GET /repos/acme/app/actions/runners/7": answer(http.StatusOK, `{"id":7,"status":"online","busy":true}`),
		"GET /repos/acme/app/actions/runners/8": answer(http.StatusNotFound, `{}`),
		"GET /repos/acme/app/actions/jobs/9":    answer(http.StatusOK, `{"status":"completed","conclusion":"success","runner_name":"r","completed_at":"2026-12-29T00:00:00Z"}`),
		"GET /repos/acme/app/actions/jobs/10":   answer(http.StatusNotFound, `{}`),
	})
	ctx := context.Background()
	if status, err := client.RunnerStatus(ctx, 42, "acme", "app", 7); err != nil || status != (RunnerStatus{Online: true, Busy: true}) {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if _, err := client.RunnerStatus(ctx, 42, "acme", "app", 8); !errors.Is(err, ErrGone) {
		t.Fatalf("missing runner = %v", err)
	}
	if job, err := client.WorkflowJob(ctx, 42, "acme", "app", 9); err != nil || job.Status != "completed" || job.Conclusion != "success" || job.RunnerName != "r" || job.CompletedAt == "" {
		t.Fatalf("job = %+v, %v", job, err)
	}
	if _, err := client.WorkflowJob(ctx, 42, "acme", "app", 10); !errors.Is(err, ErrGone) {
		t.Fatalf("missing job = %v", err)
	}
}

func TestRemoveRunnerID(t *testing.T) {
	client := jitClient(t, map[string]http.HandlerFunc{
		"DELETE /repos/acme/app/actions/runners/7": answer(http.StatusNoContent, ""),
		"DELETE /repos/acme/app/actions/runners/8": answer(http.StatusNotFound, "{}"),
		"DELETE /repos/acme/app/actions/runners/9": answer(http.StatusUnprocessableEntity, "{}"),
	})
	ctx := context.Background()
	for _, id := range []int64{7, 8} {
		if err := client.RemoveRunnerID(ctx, 42, "acme", "app", id); err != nil {
			t.Fatalf("remove %d = %v", id, err)
		}
	}
	if err := client.RemoveRunnerID(ctx, 42, "acme", "app", 9); !errors.Is(err, ErrRunnerBusy) {
		t.Fatalf("busy = %v", err)
	}
}
