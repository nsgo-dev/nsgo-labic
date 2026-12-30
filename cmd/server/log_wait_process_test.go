package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// Requests that wait for a log leave the connections of the database to others, and end when the control plane stops.
func TestPostgresWaitingLogsHoldNoConnection(t *testing.T) {
	const connections = 3
	dsn, _ := newDatabase(t)
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := address.Query()
	query.Set("pool_max_conns", strconv.Itoa(connections))
	address.RawQuery = query.Encode()
	p := startWith(t, address.String(), writeKey(t), []string{
		"LABIC_BUILDS_ENABLED=true", "LABIC_BUILD_LAUNCHER=hosts", "LABIC_BUILD_SECRETS_KEY=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "LABIC_BUILD_ARTIFACT_DIR=" + t.TempDir(),
	})
	eventually(t, "the process serves", p, p.healthy)

	ctx := t.Context()
	db, err := store.OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	user, err := db.UpsertUser(ctx, 1, "alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := db.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	build, err := db.CreateBuild(ctx, store.Build{WorkspaceID: workspace.ID, UserID: user.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".", Target: "linux_x64",
		HostOS: store.OSLinux, Pool: store.PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7}, store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 30}, store.MonthStart(now), now)
	if err != nil {
		t.Fatal(err)
	}
	client := func(token string) *cloudapi.Client {
		t.Helper()
		sum := sha256.Sum256([]byte(token))
		if _, err := db.CreateAPIToken(ctx, hex.EncodeToString(sum[:]), store.APIToken{
			UserID: user.ID, Name: "Phone", Client: cloudapi.ClientApp, Scopes: []string{string(cloudapi.ScopeRead)}, CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		return cloudapi.New(p.url, cloudapi.Options{Token: token})
	}

	// Each token may have two requests that wait.
	answered := make(chan error, 2*connections)
	for i := range connections {
		waits := client("nsgocloud_" + strconv.Itoa(i))
		for range 2 {
			go func() {
				_, err := waits.Logs(ctx, strconv.FormatInt(build.ID, 10), cloudapi.LogQuery{Wait: cloudapi.LongestLogWait})
				answered <- err
			}()
		}
	}
	time.Sleep(2 * time.Second)
	other := client("nsgocloud_other")
	for range 10 {
		quick, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := other.Me(quick)
		cancel()
		if err != nil {
			t.Fatalf("another request beside those that wait: %v\n%s", err, p.output())
		}
	}
	if len(answered) != 0 {
		t.Fatalf("%d requests did not wait: %v\n%s", len(answered), <-answered, p.output())
	}

	stopped := time.Now()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	for range 2 * connections {
		if err := <-answered; err != nil {
			t.Errorf("a request that waited when the control plane stopped: %v", err)
		}
	}
	eventually(t, "the process stops", p, p.ended)
	if code, took := p.cmd.ProcessState.ExitCode(), time.Since(stopped); code != 0 || took > 8*time.Second {
		t.Errorf("exit code %d after %s:\n%s", code, took, p.output())
	}
}
