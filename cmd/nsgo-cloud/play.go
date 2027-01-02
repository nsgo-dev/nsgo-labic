package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
)

type playEvent struct {
	app, tag, commit string
	submit           bool
}

func (e *playEvent) bind(repo string) error {
	if !e.submit {
		if e.tag != "" || e.commit != "" {
			return errors.New("a preview only takes a build ID and optional app ID")
		}
		return nil
	}
	if e.app == "" {
		return errors.New("specify the authorized Android package with --app")
	}
	if os.Getenv("GITHUB_ACTIONS") != "true" && e.tag != "" && e.commit != "" {
		return nil
	}
	tag, ok := strings.CutPrefix(os.Getenv("GITHUB_REF"), "refs/tags/")
	sha := os.Getenv("GITHUB_SHA")
	if !ok || tag == "" || sha == "" || os.Getenv("GITHUB_EVENT_NAME") != "push" || !strings.EqualFold(os.Getenv("GITHUB_REPOSITORY"), repo) || os.Getenv("GITHUB_REF_PROTECTED") != "true" {
		return errors.New("expected a protected tag push for this repository, or explicit --tag and --commit outside GitHub Actions")
	}
	if e.tag != "" && e.tag != tag || e.commit != "" && e.commit != sha {
		return errors.New("release arguments differ from the protected tag push")
	}
	e.tag, e.commit = tag, sha
	return nil
}

func (e playEvent) check(p cloudapi.Project) error {
	if !e.submit {
		return nil
	}
	if p.Automatic {
		return errors.New("this app already has a Cloud publisher")
	}
	if !p.Ready || p.BuildNumber < 1 {
		return errors.New("connect Android signing and set a positive build_number first")
	}
	if sha, err := hex.DecodeString(e.commit); err != nil || len(sha) != 20 || e.commit != p.Commit || e.tag != p.Tag || e.app != p.Identifier || e.app == "" || e.tag == "" {
		return errors.New("release must match the authorized app, version tag and default branch commit")
	}
	return nil
}

func playBuildMatches(b cloudapi.Build, w, repo string, p cloudapi.Project, submit bool) bool {
	if b.Workspace != w || b.Repository != repo || b.Target != "android_arm64" || b.Channel != cloudapi.ChannelStore || b.Signing != cloudapi.SigningSigned || b.Status != cloudapi.BuildSucceeded || b.Publication != "" {
		return false
	}
	if b.Ref == p.Tag {
		return b.CommitSHA == p.Commit
	}
	return !submit && b.Ref == p.Tag+"-build."+strconv.Itoa(p.BuildNumber)
}

// playCommand keeps the developer's Play credentials on the machine running this command. A preview can only download an existing build.
func playCommand(ctx context.Context, args []string) error {
	var e playEvent
	var id string
	fs := flag.NewFlagSet("play", flag.ContinueOnError)
	fs.StringVar(&id, "build", "", "existing signed Cloud build to preview")
	fs.BoolVar(&e.submit, "submit", false, "build a version tag and submit it to production")
	fs.StringVar(&e.app, "app", "", "expected Android package name")
	fs.StringVar(&e.tag, "tag", "", "version tag (defaults to a GitHub tag push)")
	fs.StringVar(&e.commit, "commit", "", "full tag commit SHA")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 || e.submit == (id != "") || strings.Trim(id, "0123456789") != "" || strings.HasPrefix(id, "0") {
		return errors.New("choose --build ID to preview or --submit --app ID for a version tag")
	}
	project := "."
	if fs.NArg() == 1 {
		project = fs.Arg(0)
	}
	repo, dir, err := projectPath(project)
	if err != nil {
		return err
	}
	if err = e.bind(repo); err != nil {
		return err
	}
	tool, err := exec.LookPath("nsgo")
	if err != nil {
		return errors.New("install nsgo with publish support on this runner")
	}
	c, me, err := session(ctx)
	if err != nil {
		return err
	}
	w, in, p, err := selectProject(ctx, c, me, repo, dir, "android_arm64")
	if err != nil {
		return err
	}
	if err = e.check(p); err != nil {
		return err
	}
	if e.app != "" && e.app != p.Identifier {
		return errors.New("unexpected Android package name")
	}
	tmp, err := os.MkdirTemp("", "nsgo-play-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	var b cloudapi.BuildDetail
	if e.submit {
		if err = publish.CheckPlayAccess(ctx, tool, tmp, p.Identifier, p.BuildNumber); err != nil {
			return err
		}
		b, err = startPackage(ctx, c, w, in, p)
	} else {
		b, err = c.Build(ctx, id)
	}
	if err != nil {
		return err
	}
	if (id != "" && id != b.ID) || b.Workspace != w || !strings.EqualFold(b.Repository, repo) || b.Target != in.Target {
		return errors.New("wrong Play build")
	}
	repo = b.Repository
	b, err = waitForPackage(ctx, c, b, b.CommitSHA)
	if err != nil {
		return err
	}
	if !playBuildMatches(b.Build, w, repo, p, e.submit) {
		return errors.New("not a signed, unpublished build for this project and tag")
	}
	file, err := downloadPackage(ctx, c, b, tmp)
	if err != nil {
		return err
	}
	version := strings.TrimPrefix(path.Base(p.Tag), "v")
	if err = publish.LocalPlay(ctx, tool, file, p.Identifier, version, p.BuildNumber, e.submit); err != nil {
		return err
	}
	if e.submit {
		fmt.Printf("Google Play confirmed the production submission for %s (%d). Review and availability are separate.\n", p.Identifier, p.BuildNumber)
	} else {
		fmt.Printf("Preview passed for %s (%d). No Google Play upload was made.\n", p.Identifier, p.BuildNumber)
	}
	return nil
}
