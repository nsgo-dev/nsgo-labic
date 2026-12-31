package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestMemoryBuildsByCommit(t *testing.T)   { testBuildsByCommit(t, NewMemory()) }
func TestPostgresBuildsByCommit(t *testing.T) { testBuildsByCommit(t, testStore(t)) }

func testBuildsByCommit(t *testing.T, st Store) {
	ctx, now := context.Background(), time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	alice, err := st.UpsertUser(ctx, 961, "commit-alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 962, "commit-bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	mine, err := st.PersonalWorkspace(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.PersonalWorkspace(ctx, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	builds := []Build{}
	add := func(workspace, repository int64, kind, ref, commit, target string, ended BuildStatus) {
		t.Helper()
		b, err := st.CreateBuild(ctx, Build{WorkspaceID: workspace, UserID: alice.ID, RepositoryGitHubID: repository, Repository: "acme/app", RefKind: kind, Ref: ref, CommitSHA: commit,
			AppDir: ".", Target: target, HostOS: OSLinux, Pool: PoolPlatform}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 1}, now, now)
		if err == nil && ended != "" {
			_, _, err = st.FinishBuild(ctx, b.ID, ended, "", now)
		}
		if err != nil {
			t.Fatal(err)
		}
		builds = append(builds, b)
	}
	add(mine.ID, 7, RefBranch, "main", "aaa", "web", BuildSucceeded)       // 0
	add(mine.ID, 7, RefTag, "v1", "aaa", "web", BuildSucceeded)            // 1: a tag on the same commit
	add(mine.ID, 7, RefBranch, "main", "aaa", "linux_x64", BuildFailed)    // 2
	add(mine.ID, 8, RefBranch, "main", "aaa", "web", BuildSucceeded)       // 3: another repository
	add(other.ID, 7, RefBranch, "main", "aaa", "web", BuildSucceeded)      // 4: another workspace
	add(mine.ID, 7, RefBranch, "main", "bbb", "web", BuildFailed)          // 5: the next commit
	add(mine.ID, 7, RefBranch, "main", "bbb", "linux_x64", BuildSucceeded) // 6
	add(mine.ID, 7, RefBranch, "main", "aaa", "web", BuildFailed)          // 7: an older commit again
	add(mine.ID, 7, "", "bbb", "bbb", "web", "")                           // 8: by its id
	numbers := func(list []Build) []int {
		out := []int{}
		for _, b := range list {
			out = append(out, slices.IndexFunc(builds, func(have Build) bool { return have.ID == b.ID }))
		}
		return out
	}
	for name, tc := range map[string]struct {
		filter BuildFilter
		want   [][]int
		more   bool
	}{
		"all":           {BuildFilter{Limit: 20}, [][]int{{8}, {7, 2, 0}, {6, 5}, {3}, {1}}, false},
		"whole commits": {BuildFilter{Limit: 2}, [][]int{{8}, {7, 2, 0}}, true},
		"exactly full":  {BuildFilter{Limit: 4}, [][]int{{8}, {7, 2, 0}}, true},
		"one over":      {BuildFilter{Limit: 5}, [][]int{{8}, {7, 2, 0}, {6, 5}}, true},
		"cursor":        {BuildFilter{Before: builds[7].ID, Limit: 3}, [][]int{{6, 5}, {3}}, true},
		"last page":     {BuildFilter{Before: builds[3].ID, Limit: 1}, [][]int{{1}}, false},
		"past the end":  {BuildFilter{Before: builds[1].ID, Limit: 1}, [][]int{}, false},
		"filtered":      {BuildFilter{RepositoryGitHubID: 7, Target: "web", Statuses: []BuildStatus{BuildFailed, BuildSucceeded}, Limit: 20}, [][]int{{7, 0}, {5}, {1}}, false},
	} {
		groups, more, err := st.BuildsByCommit(ctx, mine.ID, tc.filter)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := [][]int{}
		for _, group := range groups {
			got = append(got, numbers(group))
		}
		if !slices.EqualFunc(got, tc.want, slices.Equal[[]int]) || more != tc.more {
			t.Errorf("%s = %v and more %v, want %v and %v", name, got, more, tc.want, tc.more)
		}
	}
	for of, want := range map[int][]int{0: {7, 2, 0}, 7: {7, 2, 0}, 1: {1}, 3: {3}, 4: {4}, 5: {6, 5}, 8: {8}} {
		list, err := st.CommitBuilds(ctx, builds[of])
		if err != nil || !slices.Equal(numbers(list), want) {
			t.Errorf("the builds with %d = %v, %v, want %v", of, numbers(list), err, want)
		}
	}
}
