package store

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemoryAPIRequests(t *testing.T) {
	st := NewMemory()
	testAPIRequests(t, st, st)
}

// TestPostgresAPIRequests uses a second pool as another server process would.
func TestPostgresAPIRequests(t *testing.T) {
	st := testStore(t)
	other, err := OpenPostgres(t.Context(), os.Getenv("LABIC_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	testAPIRequests(t, st, other)
}

func testAPIRequests(t *testing.T, st, other Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	alice, err := st.UpsertUser(ctx, 1, "alice", "", "")
	must(err)
	bob, err := st.UpsertUser(ctx, 2, "bob", "", "")
	must(err)
	workspace, err := st.PersonalWorkspace(ctx, alice.ID)
	must(err)
	start := func(st Store, request int64) (Build, error) {
		return st.CreateBuild(ctx, Build{
			WorkspaceID: workspace.ID, UserID: alice.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".", Target: "linux_x64",
			HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, APIRequestID: request,
		}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 5}, MonthStart(now), now)
	}
	builds := func() int {
		t.Helper()
		all, err := st.BuildsByWorkspace(ctx, workspace.ID, BuildFilter{Limit: 100})
		must(err)
		return len(all)
	}

	// Two processes get the same key at the same moment, again and again.
	for round := range 20 {
		asked := APIRequest{UserID: alice.ID, Key: "round-" + string(rune('a'+round)), Hash: "h", CreatedAt: now}
		var won atomic.Int32
		var ready, wait sync.WaitGroup
		ready.Add(8)
		for i := range 8 {
			wait.Go(func() {
				from := []Store{st, other}[i%2]
				ready.Done()
				ready.Wait()
				held, isNew, err := from.HoldAPIRequest(ctx, asked)
				if err != nil {
					t.Error(err)
				} else if isNew {
					won.Add(1)
					if _, err := start(from, held.ID); err != nil {
						t.Error(err)
					}
				} else if held.Hash != "h" || held.ID == 0 {
					t.Errorf("held = %+v", held)
				}
			})
		}
		wait.Wait()
		if won.Load() != 1 || builds() != round+1 {
			t.Fatalf("round %d: %d requests got the key, %d builds", round, won.Load(), builds())
		}
	}

	hold := func(who User, key, hash string, at time.Time, wantNew bool) APIRequest {
		t.Helper()
		held, isNew, err := other.HoldAPIRequest(ctx, APIRequest{UserID: who.ID, Key: key, Hash: hash, CreatedAt: at})
		must(err)
		if isNew != wantNew {
			t.Fatalf("hold %s at %s = %v, want %v", key, at.Format(time.TimeOnly), isNew, wantNew)
		}
		return held
	}
	first := hold(alice, "key", "one", now, true)
	hold(bob, "key", "two", now, true)
	if held := hold(alice, "key", "two", now, false); held.ID != first.ID || held.Hash != "one" || held.BuildID != 0 {
		t.Errorf("held = %+v, want %+v", held, first)
	}
	build, err := start(st, first.ID)
	must(err)
	if held := hold(alice, "key", "one", now.Add(APIRequestTTL-time.Second), false); held.BuildID != build.ID {
		t.Errorf("the ended request = %+v, want build %d", held, build.ID)
	}
	must(st.ReleaseAPIRequest(ctx, first.ID))
	hold(alice, "key", "one", now, false) // A request with a build keeps its key.
	hold(alice, "key", "one", now.Add(APIRequestTTL), true)

	// A refused request frees its key at once.
	refused := hold(alice, "refused", "one", now, true)
	must(st.ReleaseAPIRequest(ctx, refused.ID))
	hold(alice, "refused", "two", now, true)

	// A request that a process left behind loses its key, and starts nothing when it was only slow.
	slow := hold(alice, "slow", "one", now, true)
	hold(alice, "slow", "one", now.Add(apiRequestRun-time.Second), false)
	next := hold(alice, "slow", "one", now.Add(apiRequestRun), true)
	before := builds()
	if _, err := start(st, slow.ID); !errors.Is(err, ErrConflict) || builds() != before {
		t.Errorf("the slow request started a build: %v", err)
	}
	must(st.ReleaseAPIRequest(ctx, slow.ID))
	_, err = start(st, next.ID)
	must(err)
	if _, err := start(st, next.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("a request started two builds: %v", err)
	}

	hold(alice, "old", "one", now, true)
	hold(alice, "young", "one", now.Add(time.Second), true)
	must(st.PruneAPIRequests(ctx, now.Add(APIRequestTTL)))
	hold(alice, "old", "one", now, true)
	hold(alice, "young", "one", now.Add(2*time.Second), false)
}
