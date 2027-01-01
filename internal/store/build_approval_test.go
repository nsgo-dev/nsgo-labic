package store

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestMemoryBuildApproval(t *testing.T)   { testBuildApproval(t, NewMemory()) }
func TestPostgresBuildApproval(t *testing.T) { testBuildApproval(t, testStore(t)) }

func testBuildApproval(t *testing.T, st Store) {
	c := newEventCase(t, st)
	launch := func(token string) (Build, error) {
		return st.LaunchNextBuild(c.ctx, c.workspace.ID, Launch{WorkspaceMax: 9, PlatformMax: 9, TokenHash: token, RunnerSuffix: token}, c.now)
	}
	waits := func(b *Build) { b.Status = BuildAwaitingApproval }

	waiting, err := c.build(waits)
	c.must(err)
	if waiting.Status != BuildAwaitingApproval || waiting.ApprovedBy != "" || waiting.ApprovedAt != nil || !waiting.WaitsSince().Equal(c.now) {
		t.Fatalf("waiting = %+v", waiting)
	}
	if b, err := launch("one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a build without its approval got a machine: %+v, %v", b, err)
	}
	usage, err := st.BuildUsage(c.ctx, c.workspace.ID, MonthStart(c.now))
	c.must(err)
	if usage.Reserved != 30 {
		t.Errorf("reserved = %d, want 30", usage.Reserved)
	}
	open, err := st.OpenBuilds(c.ctx)
	c.must(err)
	if !slices.ContainsFunc(open, func(b Build) bool { return b.ID == waiting.ID }) {
		t.Error("the build that waits is not open")
	}

	later := c.now.Add(time.Hour)
	approved, err := st.ApproveBuild(c.ctx, waiting.ID, "ada", later)
	c.must(err)
	if approved.Status != BuildQueued || approved.ApprovedBy != "ada" || approved.ApprovedAt == nil || !approved.ApprovedAt.Equal(later) {
		t.Fatalf("approved = %+v", approved)
	}
	if b, refused, err := st.RefuseBuild(c.ctx, waiting.ID, "Rejected by bob.", later); err != nil || refused || b.Status != BuildQueued {
		t.Errorf("a rejection after the approval = %+v, %v, %v", b, refused, err)
	}
	if _, err := st.ApproveBuild(c.ctx, waiting.ID, "bob", later); !errors.Is(err, ErrNotFound) {
		t.Errorf("a second approval = %v", err)
	}
	launched, err := launch("two")
	c.must(err)
	if launched.ID != waiting.ID || launched.ApprovedBy != "ada" {
		t.Fatalf("launched = %+v", launched)
	}

	// A machine that is on its way loses a build that has to wait after all.
	if _, err := st.HoldBuild(c.ctx, launched.ID, "another", later); !errors.Is(err, ErrNotFound) {
		t.Errorf("hold by another machine = %v", err)
	}
	held, err := st.HoldBuild(c.ctx, launched.ID, launched.RunnerID, later)
	c.must(err)
	if held.Status != BuildAwaitingApproval || held.RunnerID != "" || !held.WaitsSince().Equal(later) {
		t.Errorf("held = %+v", held)
	}
	if b, err := st.ClaimBuild(c.ctx, "two", "session", c.now); !errors.Is(err, ErrNotFound) {
		t.Errorf("the machine claimed it anyway: %+v, %v", b, err)
	}
	ended, changed, err := st.RefuseBuild(c.ctx, held.ID, "Rejected by ada.", later)
	if err != nil || !changed || ended.Status != BuildCancelled || ended.BilledCredits != 0 {
		t.Errorf("rejected = %+v, %v, %v", ended, changed, err)
	}
	if _, err := st.ApproveBuild(c.ctx, held.ID, "ada", later); !errors.Is(err, ErrNotFound) {
		t.Errorf("an approval after the end = %v", err)
	}
}

func TestMemorySigningApproval(t *testing.T)   { testSigningApproval(t, NewMemory()) }
func TestPostgresSigningApproval(t *testing.T) { testSigningApproval(t, testStore(t)) }

func testSigningApproval(t *testing.T, st Store) {
	c := newEventCase(t, st)
	required := func() bool {
		t.Helper()
		required, err := st.SigningApproval(c.ctx, c.workspace.ID, 7)
		c.must(err)
		return required
	}
	if err := st.SetSigningApproval(c.ctx, c.workspace.ID, 7, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a repository that is not here = %v", err)
	}
	if required() {
		t.Error("a repository that is not here asks for approvals")
	}
	repo := WorkspaceRepository{WorkspaceID: c.workspace.ID, GitHubID: 7, InstallationGitHubID: 10, FullName: "acme/app", SigningApproval: true}
	c.must(st.SaveWorkspaceRepository(c.ctx, repo))
	if required() {
		t.Fatal("saving a repository turned approvals on")
	}
	c.must(st.SetSigningApproval(c.ctx, c.workspace.ID, 7, true))
	repo.SigningApproval = false
	c.must(st.SaveWorkspaceRepository(c.ctx, repo))
	repos, err := st.WorkspaceRepositories(c.ctx, c.workspace.ID)
	c.must(err)
	if !required() || !repos[0].SigningApproval {
		t.Fatal("saving a repository forgot the choice of its admin")
	}
	c.must(st.SetSigningApproval(c.ctx, c.workspace.ID, 7, false))
	if required() {
		t.Error("approvals are still on")
	}
}
