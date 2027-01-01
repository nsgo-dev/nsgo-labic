package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPostgresRemotePublisher exercises the actual HTTP handlers, vault, claim fence and short-lived artifact link without invoking a store.
func TestPostgresRemotePublisher(t *testing.T) {
	t.Run("release", func(t *testing.T) { testRemotePublisher(t, false) })
	t.Run("candidate", func(t *testing.T) { testRemotePublisher(t, true) })
}
func testRemotePublisher(t *testing.T, candidate bool) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	dsn, _ := newDatabase(t)
	db, err := store.OpenPostgres(ctx, dsn)
	must(err)
	defer db.Close()
	must(db.Migrate(ctx))
	u, err := db.UpsertUser(ctx, 1, "alice", "", "")
	must(err)
	w, err := db.PersonalWorkspace(ctx, u.ID)
	must(err)
	box, err := secretbox.New([]byte(rand.Text() + rand.Text()))
	must(err)
	vault := secretbox.NewVault(box, nil)
	now := time.Now()
	tr := store.BuildTrigger{WorkspaceID: w.ID, UserID: u.ID, RepositoryGitHubID: 5, RefKind: store.RefTag, Pattern: "examples/chat/v*", Target: "android_arm64", Channel: "store", AppDir: "examples/chat", Pool: store.PoolPlatform, SigningPolicy: "required", StoreApp: "dev.example.chat", CreatedAt: now}
	name := "app.aab"
	if candidate {
		tr.Target = "ios"
		name = "app.ipa"
	}
	key := json.RawMessage(`{"key_id":"` + rand.Text() + `"}`)
	tr.PublishKey, err = (publish.Authorization{Key: key}).Seal(ctx, vault, tr)
	must(err)
	tr, err = db.CreateBuildTrigger(ctx, tr)
	must(err)
	build := store.Build{WorkspaceID: w.ID, UserID: u.ID, RepositoryGitHubID: 5, Repository: "org/chat", AppDir: tr.AppDir, Target: tr.Target, Channel: tr.Channel, Pool: tr.Pool, HostOS: store.OSLinux, Ref: "examples/chat/v1.2.3", RefKind: store.RefTag, OnPush: true, TriggerID: tr.ID, DeliveryID: "delivery", Publication: "pending", SigningPolicy: tr.SigningPolicy, RetentionDays: 7}
	if candidate {
		build.OnPush = false
		build.TriggerID = 0
		build.DeliveryID = ""
		build.Publication = ""
		build.Ref += "-build.5"
		build.CommitSHA = "abc"
		build.HostOS = store.OSMacOS
	}
	b, err := db.CreateBuild(ctx, build, store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 5}, store.MonthStart(now), now)
	must(err)
	launch := store.Launch{WorkspaceMax: 1, PlatformMax: 1, TokenHash: "launch", RunnerSuffix: "a"}
	if candidate {
		host, e := db.CreateBuildHost(ctx, store.BuildHost{Name: "mac", OS: store.OSMacOS}, "mac", now)
		must(e)
		_, err = db.LaunchHostBuild(ctx, w.ID, host, launch, now)
	} else {
		_, err = db.LaunchNextBuild(ctx, w.ID, launch, now)
	}
	must(err)
	_, err = db.ClaimBuild(ctx, "launch", "session", now)
	must(err)
	dir := t.TempDir()
	body := []byte(rand.Text())
	must(os.WriteFile(filepath.Join(dir, "package"), body, 0600))
	a, err := db.ReserveBuildArtifact(ctx, store.BuildArtifact{BuildID: b.ID, Name: name, Size: int64(len(body)), SHA256: fmt.Sprintf("%x", sha256.Sum256(body)), StorageKey: "package", ExpiresAt: now.Add(time.Hour)}, store.ArtifactLimits{Bytes: 100, Files: 3})
	must(err)
	must(db.CommitBuildArtifact(ctx, a.ID, now.Add(time.Hour)))
	must(db.SetBuildSigning(ctx, b.ID, "signed", nil))
	_, _, err = db.FinishBuild(ctx, b.ID, store.BuildSucceeded, "", now)
	must(err)
	token := rand.Text() + rand.Text()
	scope := config.Publisher{Workspace: w.ID, Repository: 5, App: tr.StoreApp, Target: tr.Target, Directory: tr.AppDir, Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(token)))}
	host := httptest.NewUnstartedServer(nil)
	defer host.Close()
	app, err := server.New(config.Config{BaseURL: "http://" + host.Listener.Addr().String(), SecretKey: []byte(rand.Text() + rand.Text()), Builds: config.Builds{Enabled: true, Publishers: []config.Publisher{scope}, ArtifactDir: dir}}, db, nil, nil, box)
	must(err)
	app.UseBuilds(nil, vault)
	host.Config.Handler = app.Handler()
	host.Start()
	post := func(action, bearer string, request publish.Request, status int) []byte {
		t.Helper()
		data, err := json.Marshal(request)
		must(err)
		req, err := http.NewRequest(http.MethodPost, host.URL+"/publish/"+action, bytes.NewReader(data))
		must(err)
		req.Header.Set("Authorization", "Bearer "+bearer)
		res, err := host.Client().Do(req)
		must(err)
		defer res.Body.Close()
		if res.StatusCode != status || res.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s: %d, want %d", action, res.StatusCode, status)
		}
		out, err := io.ReadAll(res.Body)
		must(err)
		return out
	}
	r := publish.Request{Target: tr.Target, App: tr.StoreApp}
	post("claim", "wrong", r, 401)
	post("claim", token, publish.Request{Target: r.Target, App: "dev.example.other"}, 400)
	if candidate {
		_, err := db.QueueUpload(ctx, b, tr)
		must(err)
		post("claim", token, r, 204)
		r.CanUpload = true
	}
	var job publish.Job
	must(json.Unmarshal(post("claim", token, r, 200), &job))
	if candidate && job.UploadNumber != "5" {
		t.Fatal("missing upload number")
	}
	if job.ID != b.ID || job.Version != "1.2.3" || !bytes.Equal(key, job.Auth.Key) {
		t.Fatal("unexpected job or authorization")
	}
	post("claim", token, r, 204)
	res, err := host.Client().Get(job.Package.URL)
	must(err)
	data, err := io.ReadAll(res.Body)
	res.Body.Close()
	must(err)
	if !bytes.Equal(data, body) {
		t.Fatalf("package mismatch, HTTP %d", res.StatusCode)
	}
	r.ID = b.ID
	r.State = "unknown"
	if candidate {
		r.State = "uploaded"
	}
	post("finish", token, r, 204)
	post("finish", token, r, 204)
	r.State = "submitted"
	post("finish", token, r, 409)
	post("claim", token, publish.Request{Target: r.Target, App: r.App}, 204)
}
