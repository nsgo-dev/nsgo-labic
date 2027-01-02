package main

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestStoreReleases(t *testing.T) {
	c := team()
	id := c.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Number: 5, Repository: "acme/notes", Target: "ios", Channel: cloudapi.ChannelStore, Publication: "submitted", Ref: "v1.2.3", Status: cloudapi.BuildSucceeded, CreatedAt: today}})
	h := start(t, setup{cloud: c})
	h.tab(releasesTab)
	h.wait("id:release-" + id)
	h.wait("text:/Submitted for review/")
	if h.Exists("text:/#4$/") {
		t.Fatal("ordinary builds in releases")
	}
	h.Press("id:release-" + id)
	h.wait("id:publication")
}

func TestNoStoreReleases(t *testing.T) {
	h := start(t, setup{})
	h.tab(releasesTab)
	h.wait("id:release-empty")
	h.wait("id:package-android_arm64")
	h.Press("id:package-android_arm64")
	h.wait("id:start-store")
	h.Press("id:start-cancel")
	h.gone("id:start-page")
	h.wait("text:/not enabled/")
	if h.Exists("id:connect-stores") {
		t.Fatal("link to a server with no publishing support")
	}
}

func TestCandidateUploadDisplay(t *testing.T) {
	c := team()
	var id string
	for i, state := range []string{"uploaded", "uploading", "upload_pending"} {
		id = c.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Number: int64(5 + i), Repository: "acme/notes", Target: "ios", Channel: cloudapi.ChannelStore, Publication: state, Ref: []string{"v1.2.3-build.5", "v1.2.4-build.6", "v1.2.5-build.7"}[i], Status: cloudapi.BuildSucceeded, CreatedAt: today}})
	}
	h := start(t, setup{cloud: c, os: target(), locale: "zh-Hans"})
	h.tab(releasesTab)
	h.wait("id:release-" + id)
	h.Advance(400 * time.Millisecond)
	for _, label := range []string{"等待上传", "正在上传至 Apple", "已上传至 Apple"} {
		h.wait("text:/" + label + "/")
	}
	h.Screenshot("Candidate")
}

func TestStoreReviewProgress(t *testing.T) {
	c := team()
	var id string
	for i, state := range []string{"waiting_for_review", "in_review", "rejected", "released"} {
		id = c.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Number: int64(i + 41), Repository: "acme/notes", Target: []string{"ios", "android_arm64"}[i%2], Channel: cloudapi.ChannelStore, Publication: "submitted", Review: state, Ref: []string{"v1.2.4", "v1.2.3", "v1.2.2", "v1.2.1"}[i], Status: cloudapi.BuildSucceeded, CreatedAt: today}})
	}
	h := start(t, setup{cloud: c, os: target(), locale: "zh-Hans"})
	h.tab(releasesTab)
	h.wait("id:release-" + id)
	h.Advance(400 * time.Millisecond)
	h.Screenshot("StoreReview")
	for _, label := range []string{"等待审核", "审核中", "审核未通过", "已上架"} {
		h.wait("text:/" + label + "/")
	}
}
