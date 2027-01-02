package main

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

// openDemo shows the app with made-up builds. Its server runs inside the app, so nothing goes over a network and nothing is kept.
func (a *app) openDemo() {
	started, began := a.cx.WallTime(), time.Now()
	cloud := demoCloud(func() time.Time { return started.Add(time.Since(began)) })
	step, done := a.demoStep, a.ctx.Done()
	device := core.Untracked(a.cx, a.cx.Env().DeviceName)
	acc := account{Server: defaultServer, Token: cloud.SignIn(cloudapi.ClientApp, device, cloudapi.AppScopes...), User: cloud.User}
	s := &session{account: acc, demo: true, client: cloudapi.New(defaultServer, cloudapi.Options{Token: acc.Token, Name: clientName(a.cx), Transport: cloud.Transport()}), told: core.NewSignalFunc(a.cx, nil, slices.Equal[[]string])}
	cloud.OnStart = func(b cloudapi.Build) {
		if playBuild(cloud, b, step, done) {
			b.Status = cloudapi.BuildSucceeded
			a.demoNotice(s, cloudapi.EventBuildEnded, b)
		}
	}
	s.ask = func() {
		select {
		case <-done:
		case <-time.After(2 * step):
			a.cx.Post(func() {
				// The workspace goes with the account.
				if a.session.GetUntracked() != s || s.deleting {
					return
				}
				b := demoRelease(cloud.Now())
				b.ID = cloud.AddBuild(b)
				a.demoNotice(s, cloudapi.EventApprovalNeeded, b.Build)
			})
		}
	}
	a.target = ""
	a.open(s)
}

// demoNotice shows the notification that the server would send of a build, where the demo's settings ask for it.
func (a *app) demoNotice(s *session, event string, b cloudapi.Build) {
	a.cx.Post(func() {
		if a.session.GetUntracked() != s || !slices.Contains(s.told.GetUntracked(), event) {
			return
		}
		m := locales.For(a.cx)
		n := core.Notification{ID: cloudapi.BuildNotice(b.ID), Title: repositoryName(b.Repository) + " · " + lookOf(m, b.Status).word, Body: targetName(b.Target) + " · " + b.Ref}
		if err := a.cx.ShowNotification(n, nil); err != nil {
			log.Print("show a notification of the demo: ", err)
		}
	})
}

// demoRelease is a build for a store that someone else started, which waits for an approval.
func demoRelease(at time.Time) cloudapi.BuildDetail {
	return cloudapi.BuildDetail{
		Build:      cloudapi.Build{Workspace: "1", Repository: "acme/weather", Private: true, Ref: "v2.3.1", CommitSHA: "2f60b8ad95", Target: "ios", Channel: cloudapi.ChannelStore, Status: cloudapi.BuildAwaitingApproval, CreatedBy: "lin", CreatedAt: at, MaxMinutes: 30},
		SignedWith: []string{"Apple certificate: Apple Distribution: Acme (7Q4XK2M9TD)", "Profile: iOS app: Weather App Store"},
	}
}

// demoCloud returns a server with a team, a person's own workspace and builds in every state.
func demoCloud(now func() time.Time) *sandbox.Server {
	cloud := sandbox.New("ada")
	n := now()
	cloud.PushPlatforms = []string{"ios", "android"}
	cloud.Now = func() time.Time { return n.Add(-50 * time.Hour) }
	cloud.SignIn(cloudapi.ClientCLI, "MacBook Pro", cloudapi.AppScopes...)
	cloud.Now = now
	month := time.Date(n.Year(), n.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	pools := []cloudapi.Pool{cloudapi.PoolPlatform}
	target := func(id string, store bool) cloudapi.Target {
		return cloudapi.Target{ID: id, Name: targetName(id), Store: store, Pools: pools}
	}
	cloud.AddWorkspace(cloudapi.Workspace{
		StorePublishing: true, WorkspaceRef: cloudapi.WorkspaceRef{ID: "1", Name: "acme", Role: cloudapi.RoleAdmin}, Plan: cloudapi.Plan{ID: "starter", Name: "Starter"},
		Usage: cloudapi.Usage{Builds: 41, IncludedBuilds: new(int64(150)), Credits: 268, IncludedCredits: new(int64(600)), Reserved: 60, ResetsAt: month},
	}, []cloudapi.Repository{{ID: "11", FullName: "acme/notes", Private: true}, {ID: "12", FullName: "acme/weather", Private: true, StoreApps: []cloudapi.StoreApp{{Target: "ios", Identifier: "dev.acme.weather", Directory: "."}}}, {ID: "13", FullName: "acme/player"}},
		[]cloudapi.Target{target("android_arm64", true), target("ios", true), target("macos_universal", true), target("windows_x64", true), target("linux_x64", false), target("web", false)})
	cloud.AddWorkspace(cloudapi.Workspace{
		WorkspaceRef: cloudapi.WorkspaceRef{ID: "2", Name: "ada", Personal: true, Role: cloudapi.RoleOwner}, Plan: cloudapi.Plan{ID: "free", Name: "Free"},
		Usage: cloudapi.Usage{IncludedBuilds: new(int64(15)), IncludedCredits: new(int64(100)), ResetsAt: month},
	}, []cloudapi.Repository{{ID: "21", FullName: "ada/hello"}}, []cloudapi.Target{target("android_arm64", true), target("linux_x64", false), target("web", false)})

	add := func(b cloudapi.Build, before, took time.Duration, detail cloudapi.BuildDetail, log ...string) {
		b.Workspace, b.MaxMinutes, b.CreatedAt = "1", 30, n.Add(-before)
		b.Private = b.Repository != "acme/player"
		if b.Status != cloudapi.BuildQueued {
			b.StartedAt = new(b.CreatedAt.Add(40 * time.Second))
		}
		if b.Status.Ended() {
			b.FinishedAt = new(b.StartedAt.Add(took))
			b.BilledCredits = int64(took.Minutes()) + 1
		}
		detail.Build = b
		cloud.AddBuild(detail, log...)
	}
	const day = 24 * time.Hour
	for i, title := range []string{"notes", "weather", "player"} {
		for j := range 9 {
			status := cloudapi.BuildSucceeded
			if (i+j)%5 == 4 {
				status = cloudapi.BuildFailed
			}
			b := cloudapi.Build{Number: int64(1200 + i*9 + j), Repository: "acme/" + title, Ref: "main", CommitSHA: fmt.Sprintf("%07x", 0x3f1c2a7+i*7919+j*104729), Target: []string{"android_arm64", "ios", "linux_x64", "web"}[(i+j)%4], Status: status, CreatedBy: []string{"ada", "lin", "sam"}[(i*2+j)%3], OnPush: j%2 == 0}
			add(b, time.Duration(27-i*9-j)*day/2+2*day, 3*time.Minute+time.Duration(j*17)*time.Second, cloudapi.BuildDetail{}, demoLog(b, 3)...)
		}
	}
	cancelled := cloudapi.Build{Number: 1280, Repository: "acme/player", Ref: "feature/queue", CommitSHA: "b51d90e44c", Target: "windows_x64", Status: cloudapi.BuildCancelled, CreatedBy: "sam"}
	add(cancelled, 26*time.Hour, 70*time.Second, cloudapi.BuildDetail{Reason: "Cancelled by sam.", CancelledBy: "sam"}, demoLog(cancelled, 1)...)
	store := cloudapi.Build{Publication: "submitted", Number: 1281, Repository: "acme/weather", Ref: "v2.3.0", CommitSHA: "7c0e1f9a12", Target: "ios", Channel: cloudapi.ChannelStore, Status: cloudapi.BuildSucceeded, CreatedBy: "lin"}
	add(store, 5*time.Hour, 7*time.Minute+12*time.Second, cloudapi.BuildDetail{Packages: []cloudapi.Package{demoPackage("Weather-2.3.0.ipa", 18_400_000, n.Add(6*day))}}, demoLog(store, 3)...)
	good := cloudapi.Build{Number: 1282, Repository: "acme/notes", Ref: "main", CommitSHA: "91ab44d0c7", Target: "android_arm64", Status: cloudapi.BuildSucceeded, CreatedBy: "ada", OnPush: true}
	add(good, 95*time.Minute, 3*time.Minute+48*time.Second, cloudapi.BuildDetail{Packages: []cloudapi.Package{demoPackage("Notes-1.8.2-arm64.apk", 24_600_000, n.Add(7*day))}}, demoLog(good, 3)...)
	failed := cloudapi.Build{Number: 1283, Repository: "acme/notes", Ref: "feature/sync", CommitSHA: "e4d2c81b6f", Target: "linux_x64", Status: cloudapi.BuildFailed, CreatedBy: "ada"}
	log := append(demoLog(failed, 2), demoFailure...)
	excerpt := make([]cloudapi.LogLine, len(demoFailure))
	for i, line := range demoFailure {
		excerpt[i] = cloudapi.LogLine{ID: fmt.Sprint(len(log) - len(demoFailure) + i + 1), Text: line}
	}
	add(failed, 22*time.Minute, 96*time.Second, cloudapi.BuildDetail{Reason: "nsgo build failed: exit status 1", FailureExcerpt: excerpt}, log...)
	running := cloudapi.Build{Number: 1284, Repository: "acme/weather", Ref: "main", CommitSHA: "0d77fa35be", Target: "android_arm64", Status: cloudapi.BuildRunning, CreatedBy: "lin", OnPush: true}
	add(running, 3*time.Minute, 0, cloudapi.BuildDetail{}, demoLog(running, 2)...)
	queued := cloudapi.Build{Number: 1285, Repository: "acme/player", Ref: "main", CommitSHA: "5b3a9c2d10", Target: "windows_x64", Status: cloudapi.BuildQueued, CreatedBy: "sam"}
	add(queued, 40*time.Second, 0, cloudapi.BuildDetail{Reason: "Waiting for a free machine."})
	cloud.AddBuild(demoRelease(n.Add(-20 * time.Second)))
	return cloud
}

// demoPackage is only looked at: the demo offers no download.
func demoPackage(name string, size int64, expires time.Time) cloudapi.Package {
	return cloudapi.Package{ID: name, Name: name, Size: size, ExpiresAt: expires}
}

var demoFailure = []string{
	"# acme.example/notes/sync",
	"sync/merge.go:84:17: error: undefined: conflictOf",
	"sync/merge.go:91:9: error: too many return values",
	"nsgo build: 1 package failed",
}

// demoLog is the log of a build up to a stage: 1 the checkout, 2 the compiler, 3 the end.
func demoLog(b cloudapi.Build, stage int) []string {
	name := repositoryName(b.Repository)
	lines := []string{"Checking out " + b.Repository + " at " + shortCommit(b.CommitSHA), "Go 1.27.5, NSGo 0.8.0", "Downloading modules"}
	if stage >= 2 {
		lines = append(lines, "nsgo build -target "+b.Target)
		for _, pkg := range []string{"internal/store", "internal/model", "internal/net", "views/list", "views/detail", "views/settings", "locales", "assets"} {
			lines = append(lines, "compile "+name+"/"+pkg)
		}
		lines = append(lines, "link "+name)
	}
	if stage >= 3 {
		lines = append(lines, "Signing with the workspace's certificate", "Packing "+strings.ToUpper(name[:1])+name[1:], "Uploading 1 package", "Done")
	}
	return lines
}

// playBuild takes a build that someone started through its states, one step after another, and reports whether it got to the end.
func playBuild(cloud *sandbox.Server, b cloudapi.Build, step time.Duration, done <-chan struct{}) bool {
	wait := func() bool {
		select {
		case <-done:
			return false
		case <-time.After(step):
			return true
		}
	}
	started := func(d *cloudapi.BuildDetail) { d.Status, d.StartedAt = cloudapi.BuildRunning, new(cloud.Now()) }
	if !wait() || !cloud.UpdateBuild(b.ID, func(d *cloudapi.BuildDetail) { d.Status = cloudapi.BuildLaunching }) || !wait() || !cloud.UpdateBuild(b.ID, started) {
		return false
	}
	for _, line := range demoLog(b, 3) {
		if !wait() || !cloud.UpdateBuild(b.ID, nil, line) {
			return false
		}
	}
	return cloud.UpdateBuild(b.ID, func(d *cloudapi.BuildDetail) {
		d.Status, d.FinishedAt = cloudapi.BuildSucceeded, new(cloud.Now())
		d.BilledCredits = int64(d.FinishedAt.Sub(*d.StartedAt).Minutes()) + 1
	})
}
