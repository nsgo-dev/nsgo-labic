package main

import (
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

func TestRepositoryTabHistory(t *testing.T) {
	h := start(t, setup{})
	h.wait("text:/ #4$/")
	h.filter(3)
	h.wait("text:/ #3$/")
	h.tab(1)
	h.wait("id:repo-r1")
	h.wait("text:/#4.*Running/")
	h.Press("id:repo-r2")
	h.wait("id:clear-repository")
	h.wait("text:/ #1$/")
	if h.Exists("text:/ #3$/") {
		t.Fatal("the previous filter is still showing")
	}
	h.Press("id:clear-repository")
	h.wait("text:/ #4$/")
}

func TestRepositoryTabStart(t *testing.T) {
	h := start(t, setup{})
	h.wait("id:repository")
	h.tab(1)
	h.wait("id:repo-start-r2")
	h.Press("id:repo-start-r2")
	h.says("id:start-repository", "acme/site")
	h.Press("id:start-cancel")
	h.gone("id:start-page")
	h.wait("id:repo-r2")
	h.tab(0)
	h.wait("text:/ #4$/")
	if h.Exists("id:clear-repository") {
		t.Fatal("a cancelled draft changed the build filter")
	}
}

func TestRepositoryTabViewer(t *testing.T) {
	c := sandbox.New("ada")
	addTeam(c, cloudapi.RoleViewer)
	h := start(t, setup{cloud: c})
	h.tab(1)
	h.wait("id:repo-r1")
	if h.Exists("id:repo-start-r1") {
		t.Fatal("a viewer can start a build")
	}
}

func TestRepositoryTabRestoresSection(t *testing.T) {
	for section, id := range map[int]string{1: "usage-page", 2: "settings-page", 3: "repositories-page"} {
		t.Run(id, func(t *testing.T) {
			h := start(t, setup{storage: map[string]string{"section": persisted(section)}})
			h.wait("id:" + id)
		})
	}
}

func TestRepositoryTabSearch(t *testing.T) {
	h := start(t, setup{})
	h.tab(1)
	h.wait("id:repo-r2")
	h.Type("id:repos-search", "SITE")
	h.gone("id:repo-r1")
	h.wait("id:repo-r2")
	h.Type("id:repos-search", "zzz")
	h.wait("id:repos-none")
	h.Clear("id:repos-search")
	h.wait("id:repo-r1")
}

func TestRepositoryTabKeepsUnconfirmedBuild(t *testing.T) {
	h := start(t, setup{})
	h.newBuild()
	h.wait("id:start-channel")
	h.net.lose("/builds", true)
	h.Press("id:start-build")
	h.wait("id:start-problem")
	h.Press("id:start-cancel")
	h.gone("id:start-page")
	h.net.set(nil)
	h.tab(1)
	h.wait("id:repo-start-r2")
	h.Press("id:repo-start-r2")
	h.says("id:start-repository", "acme/notes")
	h.wait("id:start-problem")
	h.Press("id:start-build")
	h.wait("id:build-page >> text:Queued")
	h.Back()
	h.wait("text:/ #5$/")
	if h.Exists("text:/ #6$/") {
		t.Fatal("the retry started another build")
	}
}
