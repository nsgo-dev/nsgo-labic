package store

import "slices"

// sameCommit reports whether two builds of a workspace belong together on the pages: they build one commit of a repository under one branch or tag.
func sameCommit(a, b Build) bool {
	return a.RepositoryGitHubID == b.RepositoryGitHubID && a.CommitSHA == b.CommitSHA && a.Ref == b.Ref && a.RefKind == b.RefKind
}

// groupCommits puts builds that belong together into one group. Groups and builds stay in the order in which they come first.
func groupCommits(builds []Build) [][]Build {
	groups := [][]Build{}
	for _, b := range builds {
		at := slices.IndexFunc(groups, func(group []Build) bool { return sameCommit(group[0], b) })
		if at < 0 {
			at, groups = len(groups), append(groups, nil)
		}
		groups[at] = append(groups[at], b)
	}
	return groups
}

// pageOfCommits returns the groups of a page of about limit builds, and whether others follow. No group is split, so the last one can go over the limit.
func pageOfCommits(groups [][]Build, limit int) ([][]Build, bool) {
	total := 0
	for i, group := range groups {
		if total >= limit {
			return groups[:i], true
		}
		total += len(group)
	}
	return groups, false
}
