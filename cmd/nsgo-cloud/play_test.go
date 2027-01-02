package main

import (
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestPlayTagPush(t *testing.T) {
	const sha = "a19f1239916e2f763b53c827b34dcbc5b9fc5f22"
	const repo = "nsgo-dev/nsgo"
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_EVENT_NAME", "push")
	t.Setenv("GITHUB_REF_PROTECTED", "true")
	t.Setenv("GITHUB_REPOSITORY", repo)
	t.Setenv("GITHUB_REF", "refs/tags/examples/gallery/v1.0.0")
	t.Setenv("GITHUB_SHA", sha)
	e := playEvent{submit: true, app: "dev.nsgo.gallery"}
	if err := e.bind(repo); err != nil || e.commit != sha || e.tag != "examples/gallery/v1.0.0" {
		t.Fatal("protected tag not bound")
	}
	for key, value := range map[string]string{"GITHUB_REF_PROTECTED": "false", "GITHUB_EVENT_NAME": "pull_request", "GITHUB_REPOSITORY": "other/nsgo", "GITHUB_SHA": "another", "GITHUB_REF": "refs/heads/main"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			if e.bind(repo) == nil {
				t.Fatal("explicit arguments bypassed event scope")
			}
		})
	}
}

func TestPlayReleaseScope(t *testing.T) {
	const sha = "a19f1239916e2f763b53c827b34dcbc5b9fc5f22"
	p := cloudapi.Project{Identifier: "dev.nsgo.gallery", Tag: "examples/gallery/v1.0.0", Commit: sha, BuildNumber: 8, Ready: true}
	event := playEvent{app: p.Identifier, commit: sha, tag: p.Tag, submit: true}
	if err := event.check(p); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*playEvent){
		func(e *playEvent) { e.app = "dev.example.other" },
		func(e *playEvent) { e.commit = "" },
		func(e *playEvent) { e.tag += "-build.8" },
		func(e *playEvent) { e.tag = "v1.0.0" },
	} {
		e := event
		change(&e)
		if e.check(p) == nil {
			t.Fatal("accepted an event outside the authorized release")
		}
	}
	p.Automatic = true
	if event.check(p) == nil {
		t.Fatal("two publishers would claim the same release")
	}
}

func TestPlayPackageScope(t *testing.T) {
	p := cloudapi.Project{Identifier: "dev.nsgo.gallery", Tag: "examples/gallery/v1.0.0", BuildNumber: 8, Commit: "a19f1239916e2f763b53c827b34dcbc5b9fc5f22"}
	b := cloudapi.Build{ID: "34", Workspace: "2", Repository: "nsgo-dev/nsgo", Ref: p.Tag, Target: "android_arm64", Channel: cloudapi.ChannelStore, Signing: cloudapi.SigningSigned, Status: cloudapi.BuildSucceeded, CommitSHA: p.Commit}
	scope := func(b cloudapi.Build, submit bool) bool { return playBuildMatches(b, "2", "nsgo-dev/nsgo", p, submit) }
	if !scope(b, true) {
		t.Fatal("formal release refused")
	}
	for _, change := range []func(*cloudapi.Build){
		func(b *cloudapi.Build) { b.Workspace = "3" },
		func(b *cloudapi.Build) { b.Repository = "other/nsgo" },
		func(b *cloudapi.Build) { b.Ref = "other/v1.0.0" },
		func(b *cloudapi.Build) { b.Target = "ios" },
		func(b *cloudapi.Build) { b.Signing = "" },
		func(b *cloudapi.Build) { b.Status = cloudapi.BuildQueued },
		func(b *cloudapi.Build) { b.Channel = "dev" },
		func(b *cloudapi.Build) { b.Publication = "unknown" },
	} {
		other := b
		change(&other)
		if scope(other, true) || scope(other, false) {
			t.Fatal("unverified build accepted")
		}
	}
	b.CommitSHA = "bb9f1239916e2f763b53c827b34dcbc5b9fc5f22"
	if scope(b, true) {
		t.Fatal("unrelated commit accepted")
	}
	b.Ref += "-build.8"
	if scope(b, true) || !scope(b, false) {
		t.Fatal("candidate must be preview-only")
	}
	b.Ref += "9"
	if scope(b, false) {
		t.Fatal("wrong candidate accepted")
	}
}
