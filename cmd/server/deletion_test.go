package main

import (
	"context"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// TestPostgresDeleteCustomer runs the SQL of the runbook, so a change of the schema cannot break what an operator needs when a customer asks for a deletion.
func TestPostgresDeleteCustomer(t *testing.T) {
	address, conn := newDatabase(t)
	ctx, now := context.Background(), time.Now()
	db, err := store.OpenPostgres(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.Migrate(ctx))
	alice, err := db.UpsertUser(ctx, 11, "alice", "", "")
	must(err)
	bob, err := db.UpsertUser(ctx, 12, "bob", "", "")
	must(err)
	personal, err := db.PersonalWorkspace(ctx, alice.ID)
	must(err)
	stays, err := db.CreateWorkspace(ctx, bob.ID, "Stays", now)
	must(err)
	invitation, err := db.Invite(ctx, store.Invitation{WorkspaceID: stays.ID, GitHubID: 11, Login: "alice", Role: store.RoleDeveloper, InvitedBy: "bob", ExpiresAt: now.Add(time.Hour)})
	must(err)
	_, err = db.AcceptInvitation(ctx, invitation.ID, alice, -1, now)
	must(err)
	must(db.RevokeAccess(ctx, 11, "alice", now))
	for _, workspace := range []store.Workspace{personal, stays} {
		build, err := db.CreateBuild(ctx, store.Build{
			WorkspaceID: workspace.ID, UserID: alice.ID, CreatedBy: "alice", RepositoryGitHubID: 101, Repository: "acme/one", Ref: "main", Target: "linux_x64",
			HostOS: store.OSLinux, Pool: store.PoolPlatform, CreditsPerMinute: 1,
		}, store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 1}, store.MonthStart(now), now)
		must(err)
		_, _, err = db.FinishBuild(ctx, build.ID, store.BuildSucceeded, "", now)
		must(err)
		_, err = conn.Exec(ctx, `insert into build_artifacts (build_id, name, size, sha256, storage_key, expires_at) values ($1, 'app.zip', 1, $2, $3, $4)`, build.ID, strings.Repeat("0", 64), workspace.Name, now.Add(time.Hour))
		must(err)
	}

	runbook, err := os.ReadFile("../../docs/runbook.md")
	must(err)
	_, section, _ := strings.Cut(string(runbook), "\n## A customer asks to delete their data\n")
	section, _, _ = strings.Cut(section, "\n## ")
	blocks := regexp.MustCompile("(?s)```sql\n(.*?)```").FindAllStringSubmatch(section, -1)
	if len(blocks) != 4 {
		t.Fatalf("the section has %d SQL blocks", len(blocks))
	}
	id := func(value int64) string { return strconv.FormatInt(value, 10) }
	run := func(block int) []string {
		t.Helper()
		sql := strings.NewReplacer("<login>", "alice", "<user-id>", id(alice.ID), "<github-id>", "11", "<workspace-ids>", id(personal.ID)).Replace(blocks[block][1])
		results, err := conn.PgConn().Exec(ctx, sql).ReadAll()
		must(err)
		rows := []string{}
		for _, result := range results {
			for _, row := range result.Rows {
				values := make([]string, len(row))
				for i, value := range row {
					values[i] = string(value)
				}
				rows = append(rows, strings.Join(values, " "))
			}
		}
		return rows
	}

	if rows := run(0); len(rows) != 2 || rows[0] != id(personal.ID)+" alice t owner "+id(alice.ID)+" 11 1" || rows[1] != id(stays.ID)+" Stays f developer "+id(alice.ID)+" 11 2" {
		t.Fatalf("workspaces = %q", rows)
	}
	run(1)
	expired, err := db.ExpiredBuildArtifacts(ctx, time.Now())
	if err != nil || len(expired) != 1 || expired[0].StorageKey != personal.Name {
		t.Fatalf("expired packages = %+v, %v", expired, err)
	}
	if rows := run(2); len(rows) != 1 || rows[0] != "1" {
		t.Fatalf("left before maintenance = %q", rows)
	}
	must(db.DeleteBuildArtifact(ctx, expired[0].ID))
	if rows := run(2); len(rows) != 1 || rows[0] != "0" {
		t.Fatalf("left after maintenance = %q", rows)
	}
	run(3)

	for query, want := range map[string]int{
		`select count(*) from users`:                                                           1,
		`select count(*) from workspaces where name = 'Stays'`:                                 1,
		`select count(*) from workspaces`:                                                      1,
		`select count(*) from access_grants`:                                                   0,
		`select count(*) from build_artifacts`:                                                 1,
		`select count(*) from builds where created_by = 'deleted' and user_id = ` + id(bob.ID): 1,
		`select count(*) from builds`:                                                          1,
	} {
		var got int
		must(conn.QueryRow(ctx, query).Scan(&got))
		if got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
}
