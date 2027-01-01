package main

import (
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestStoreReleases(t *testing.T) {
	c := team()
	id := c.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Number: 5, Repository: "acme/notes", Target: "ios", Channel: cloudapi.ChannelStore, Publication: "submitted", Ref: "v1.2.3", Status: cloudapi.BuildSucceeded, CreatedAt: today}})
	h := start(t, setup{cloud: c})
	h.tab(2)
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
	h.tab(2)
	h.wait("id:release-empty")
	h.wait("text:/not enabled/")
	if h.Exists("id:connect-stores") {
		t.Fatal("link to a server with no publishing support")
	}
}
