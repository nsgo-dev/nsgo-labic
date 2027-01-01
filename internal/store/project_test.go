package store

import (
	"errors"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestPostgresProjectConnection(t *testing.T) {
	s := testStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	owner, err := s.UpsertUser(ctx, 710, "owner", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.PersonalWorkspace(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	repo := WorkspaceRepository{WorkspaceID: w.ID, GitHubID: 12, InstallationGitHubID: 14, FullName: "team/notes", DefaultBranch: "main"}
	if err = s.SaveWorkspaceRepository(ctx, repo); err != nil {
		t.Fatal(err)
	}
	trigger := BuildTrigger{WorkspaceID: w.ID, UserID: owner.ID, RepositoryGitHubID: 12, RefKind: RefTag, Pattern: "notes/v*", AppDir: "notes", Target: "ios", Channel: "store", Pool: PoolSelf, SigningPolicy: cloudapi.SigningRequired, CreatedAt: now, StoreApp: "dev.example.notes", PublishKey: "sealed"}
	c := ProjectConnection{WorkspaceID: w.ID, RepositoryGitHubID: 12, Tag: trigger.Pattern, Secrets: []BuildSecret{{Kind: "apple_profile", Name: "ios", Ciphertext: []byte("encrypted"), UpdatedAt: now}}, Trigger: &trigger}
	if err = s.ConnectProject(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.Tag = "other/v*"
	c.Secrets[0].Name = "ios_widgets"
	if err = s.ConnectProject(ctx, c); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate trigger: %v", err)
	}
	keys, err := s.BuildSecrets(ctx, w.ID, 12)
	if err != nil || len(keys) != 1 || keys[0].Name != "ios" {
		t.Fatalf("keys after rollback: %d %v", len(keys), err)
	}
	rules, err := s.SigningRules(ctx, w.ID)
	if err != nil || len(rules) != 1 || rules[0].Pattern != trigger.Pattern {
		t.Fatalf("rules after rollback: %+v %v", rules, err)
	}
}
