package main

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestDeleteCommand(t *testing.T) {
	testDeleteCommand(t, store.NewMemory())
}

// TestPostgresDeleteCommand also runs the SQL of the runbook, so a change of the schema cannot break how an operator follows a deletion.
func TestPostgresDeleteCommand(t *testing.T) {
	address, conn := newDatabase(t)
	db, err := store.OpenPostgres(context.Background(), address)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	deleted := testDeleteCommand(t, db)
	runbook, err := os.ReadFile("../../docs/runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(runbook), "\n## A customer asks to delete their data\n")
	section, _, _ = strings.Cut(section, "\n## ")
	blocks := regexp.MustCompile("(?s)```sql\n(.*?)```").FindAllStringSubmatch(section, -1)
	if len(blocks) != 1 {
		t.Fatalf("the section has %d SQL blocks", len(blocks))
	}
	rows, err := conn.Query(context.Background(), blocks[0][1])
	if err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		left[values[0].(string)+" "+strconv.FormatInt(values[1].(int64), 10)] = true
	}
	if err := rows.Err(); err != nil || len(left) != len(deleted) {
		t.Fatalf("left = %v, %v, want %v", left, err, deleted)
	}
	for _, want := range deleted {
		if !left[want] {
			t.Errorf("%s is not in %v", want, left)
		}
	}
}

// testDeleteCommand deletes a team and an account, and returns what the control plane still has to finish.
func testDeleteCommand(t *testing.T, st store.Store) []string {
	t.Helper()
	ctx, now, key := context.Background(), time.Now(), []byte("key")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	alice, err := st.UpsertUser(ctx, 11, "alice", "", "")
	must(err)
	bob, err := st.UpsertUser(ctx, 12, "bob", "", "")
	must(err)
	personal, err := st.PersonalWorkspace(ctx, alice.ID)
	must(err)
	team, err := st.CreateWorkspace(ctx, alice.ID, "Leaves", now)
	must(err)
	other, err := st.CreateWorkspace(ctx, bob.ID, "Stays", now)
	must(err)
	run := func(d deletion) (string, string) {
		t.Helper()
		out, failed := &bytes.Buffer{}, ""
		if err := d.run(ctx, out, st, key, now); err != nil {
			failed = err.Error()
		}
		return out.String(), failed
	}

	if out, failed := run(deletion{workspaceID: team.ID}); failed != "" || !strings.Contains(out, `"Leaves" (No plan): 1 members, 0 builds this month, 0 prepaid credits`) || !strings.Contains(out, `Nothing was deleted. Add --confirm "Leaves"`) {
		t.Fatalf("a look at the team = %q, %q", out, failed)
	}
	for name, refused := range map[string]struct {
		deletion
		want string
	}{
		"another name":         {deletion{workspaceID: team.ID, confirm: "Stays"}, "not the name"},
		"a personal workspace": {deletion{workspaceID: personal.ID, confirm: personal.Name}, "use --login alice"},
		"an unknown workspace": {deletion{workspaceID: 999999}, "does not exist"},
		"an unknown login":     {deletion{login: "carol"}, "no account has the login carol"},
		"the only owner":       {deletion{login: "alice", confirm: "alice"}, "only owner"},
	} {
		if out, failed := run(refused.deletion); !strings.Contains(failed, refused.want) {
			t.Errorf("%s = %q, %q", name, out, failed)
		}
	}
	must(st.SetSubscriptionPlan(ctx, other.ID, "team", false, nil))
	if _, failed := run(deletion{workspaceID: other.ID, confirm: "Stays"}); !strings.Contains(failed, "has a subscription") {
		t.Fatalf("a paid team = %q", failed)
	}

	if out, failed := run(deletion{workspaceID: team.ID, confirm: "Leaves"}); failed != "" || !strings.Contains(out, "The workspace is deleted.") {
		t.Fatalf("the team = %q, %q", out, failed)
	}
	if _, failed := run(deletion{workspaceID: team.ID, confirm: "Leaves"}); !strings.Contains(failed, "deleted already") {
		t.Fatalf("the team again = %q", failed)
	}
	if out, failed := run(deletion{login: "alice"}); failed != "" || !strings.Contains(out, "Add --confirm alice") {
		t.Fatalf("a look at the account = %q, %q", out, failed)
	}
	if _, failed := run(deletion{login: "alice", confirm: "bob"}); !strings.Contains(failed, "not the login") {
		t.Fatalf("another login = %q", failed)
	}
	if out, failed := run(deletion{login: "alice", confirm: "Alice"}); failed != "" || !strings.Contains(out, "The account is deleted.") {
		t.Fatalf("the account = %q, %q", out, failed)
	}
	if _, failed := run(deletion{login: "alice"}); !strings.Contains(failed, "no account") {
		t.Fatalf("the account again = %q", failed)
	}
	if _, err := st.WorkspaceByID(ctx, other.ID); err != nil {
		t.Fatalf("the other team: %v", err)
	}
	id := func(value int64) string { return strconv.FormatInt(value, 10) }
	return []string{"workspace " + id(team.ID), "workspace " + id(personal.ID), "account " + id(alice.ID)}
}
