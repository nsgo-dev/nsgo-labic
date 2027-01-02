// Command nsgo-cloud connects an NSGo project to Cloud with the owner's authorization.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func projectPath(arg string) (string, string, error) {
	if _, err := os.Stat(arg); errors.Is(err, os.ErrNotExist) && !filepath.IsAbs(arg) && !strings.HasPrefix(arg, ".") {
		parts := strings.SplitN(arg, "/", 3)
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			dir := "."
			if len(parts) == 3 {
				dir = parts[2]
			}
			return parts[0] + "/" + parts[1], dir, nil
		}
	}
	remote, err := exec.Command("git", "-C", arg, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", "", errors.New("select an NSGo project in a GitHub repository")
	}
	raw := strings.TrimSpace(string(remote))
	raw = strings.Replace(raw, "git@github.com:", "ssh://git@github.com/", 1)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "github.com" {
		return "", "", errors.New("this project needs a GitHub repository")
	}
	prefix, err := exec.Command("git", "-C", arg, "rev-parse", "--show-prefix").Output()
	return strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), strings.Trim(strings.TrimSpace(string(prefix)), "/"), err
}

func selectProject(ctx context.Context, c *cloudapi.Client, me cloudapi.Me, repo, dir, target string) (string, cloudapi.ProjectRequest, cloudapi.Project, error) {
	in := cloudapi.ProjectRequest{AppDir: dir, Target: target}
	var workspace string
	var out cloudapi.Project
	var problem error
	for _, w := range me.Workspaces {
		if w.Role != cloudapi.RoleOwner {
			continue
		}
		repos, err := c.Repositories(ctx, w.ID)
		if err != nil {
			return "", in, out, err
		}
		for _, r := range repos.Items {
			if !strings.EqualFold(repo, r.FullName) {
				continue
			}
			req := in
			req.RepositoryID = r.ID
			p, err := c.ConnectProject(ctx, w.ID, req)
			if err != nil {
				if cloudapi.CodeOf(err) == cloudapi.CodePlanRequired || cloudapi.CodeOf(err) == cloudapi.CodeTargetUnavailable {
					problem = err
					continue
				}
				return "", req, out, err
			}
			if workspace != "" {
				if out.Ready && !p.Ready {
					continue
				}
				if p.Ready == out.Ready {
					return "", in, out, errors.New("more than one owner can publish this project, choose the project in NSGo Cloud")
				}
			}
			workspace, in, out = w.ID, req, p
		}
	}
	if workspace == "" {
		if problem != nil {
			return "", in, out, problem
		}
		return "", in, out, errRepositoryAccess
	}
	return workspace, in, out, nil
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" {
		fmt.Println("nsgo-cloud connect [--store apple|play|both] [project]     Authorize Apple releases or Android signing")
		fmt.Println("nsgo-cloud status [--store apple|play|both] [project]      Check a project without making changes")
		fmt.Println("nsgo-cloud play --build ID [project]    Check a signed Cloud bundle locally without uploading")
		fmt.Println("nsgo-cloud play --submit --app ID [--tag TAG --commit SHA] [project]    Publish a version tag from your own runner using nsgo publish")
		fmt.Println("nsgo-cloud review <build-id>    Check the last verified store status")
		fmt.Println("nsgo-cloud resubmit <build-id> --notes <file> [--video <file>] --confirm    Replace review notes for the rejected iOS build and resubmit it")
		fmt.Println("nsgo-cloud upload <build-id>    Upload an iOS candidate to Apple without submitting for review")
		fmt.Println("nsgo-cloud package [project]     Build a signed package without submitting it")
		return nil
	}
	if args[0] == "play" {
		return playCommand(ctx, args[1:])
	}
	if args[0] == "review" || args[0] == "resubmit" {
		return reviewCommand(ctx, args)
	}
	if args[0] == "upload" {
		if len(args) != 2 || strings.Trim(args[1], "0123456789") != "" || args[1] == "" || args[1][0] == '0' {
			return errors.New("use nsgo-cloud upload <build-id>")
		}
		c, _, err := session(ctx)
		if err != nil {
			return err
		}
		b, err := c.Build(ctx, args[1])
		if err != nil {
			return err
		}
		out, err := c.ConnectProject(ctx, b.Workspace, cloudapi.ProjectRequest{UploadBuild: b.ID, Commit: b.CommitSHA, Target: "ios"})
		if err != nil {
			return err
		}
		if out.UploadState == "" {
			return errors.New("server did not confirm the upload request")
		}
		fmt.Printf("Build %s  %s  %s  %s\n", b.ID, out.Identifier, b.Ref, out.UploadState)
		switch out.UploadState {
		case "upload_pending", "uploading", "uploaded":
			return nil
		default:
			return errors.New("check the upload status before retrying")
		}
	}
	choice := ""
	if len(args) >= 3 && args[1] == "--store" {
		choice = args[2]
		if choice == "" {
			return errors.New("choose apple, play or both")
		}
		args = append([]string{args[0]}, args[3:]...)
	}
	targets, err := storeTargets(args[0], choice)
	if err != nil {
		return err
	}
	if len(args) > 2 || len(args) == 2 && strings.HasPrefix(args[1], "--") || args[0] != "connect" && args[0] != "status" && args[0] != "package" {
		return errors.New("use nsgo-cloud --help")
	}
	project := "."
	if len(args) == 2 {
		project = args[1]
	}
	repo, dir, err := projectPath(project)
	if err != nil {
		return err
	}
	c, me, err := session(ctx)
	if err != nil {
		return err
	}
	var problems []error
	for _, target := range targets {
		if err := connect(ctx, c, me, repo, dir, target, args[0]); err != nil {
			if args[0] != "status" {
				return err
			}
			problems = append(problems, fmt.Errorf("%s: %w", target, err))
		}
	}
	return errors.Join(problems...)
}

var errRepositoryAccess = errors.New("grant NSGo Cloud access to this GitHub repository")

func setupConsent(action string, err error) string {
	if action == "status" {
		return ""
	}
	switch {
	case cloudapi.CodeOf(err) == cloudapi.CodeTermsRequired:
		return "/terms"
	case errors.Is(err, errRepositoryAccess):
		return "/install"
	default:
		return ""
	}
}

func connect(ctx context.Context, c *cloudapi.Client, me cloudapi.Me, repo, dir, target, action string) error {
	w, in, p, err := selectProject(ctx, c, me, repo, dir, target)
	if page := setupConsent(action, err); page != "" {
		wait, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		var shown string
		for page != "" {
			if shown != page {
				if page == "/terms" {
					fmt.Fprintln(os.Stderr, "Review the updated NSGo Cloud terms in your browser. Setup resumes after you accept.")
				} else {
					fmt.Printf("Authorize %s on GitHub. Setup resumes automatically.\n", repo)
				}
				openConsent(wait, server+page)
				shown = page
			}
			select {
			case <-wait.Done():
				return err
			case <-time.After(5 * time.Second):
			}
			w, in, p, err = selectProject(wait, c, me, repo, dir, target)
			page = setupConsent(action, err)
		}
	}
	if err != nil {
		return err
	}
	fmt.Printf("%s  %s  %s  %s\n", repo, p.Identifier, p.Tag, target)
	if action == "status" {
		fmt.Printf("Signing ready: %t  Publisher configured: %t  Automatic release: %t\n", p.Ready, p.PublishingAvailable, p.Automatic && p.Ready)
		return nil
	}
	in.Commit = p.Commit
	if action == "connect" && target == "ios" && !p.Automatic {
		if !p.PublishingAvailable {
			return errors.New("automatic store submission is currently unavailable")
		}
		in.Publish, err = grant(ctx, p.Identifier)
		if err != nil {
			return err
		}
	}
	if !p.SigningAvailable {
		if target == "ios" {
			in.Apple, err = appleSigning(ctx, p)
		} else {
			in.Android, err = androidSigning()
		}
		if err != nil {
			return err
		}
	}
	if !p.Ready || in.Publish != nil {
		p, err = c.ConnectProject(ctx, w, in)
		if err != nil {
			return err
		}
	}
	if !p.Ready {
		return errors.New("signing is not ready")
	}
	if action == "connect" {
		if target == "android_arm64" && !p.Automatic {
			fmt.Println("Android signing ready. Run nsgo-cloud play on your own release runner. Play credentials stay there.")
			return nil
		}
		if !p.Automatic {
			return errors.New("automatic release was not enabled")
		}
		fmt.Println("Connected. A version tag will start the release.")
		return nil
	}
	result, err := startPackage(ctx, c, w, in, p)
	if err != nil {
		return err
	}
	return receivePackage(ctx, c, result, p.Commit)
}

func startPackage(ctx context.Context, c *cloudapi.Client, w string, in cloudapi.ProjectRequest, p cloudapi.Project) (cloudapi.BuildDetail, error) {
	target := in.Target
	b := cloudapi.StartBuild{ExpectedCommit: p.Commit, RepositoryID: in.RepositoryID, AppDir: p.Directory, Ref: "refs/tags/" + p.Tag, Target: target, Channel: "store", Pool: p.Pool, Signing: cloudapi.SigningRequired}
	key := fmt.Sprintf("package-%x", sha256.Sum256([]byte(strings.Join([]string{w, in.RepositoryID, target, p.Tag, p.Commit}, "\n"))))
	result, err := c.StartBuild(ctx, w, b, key)
	if err != nil {
		return result, err
	}
	fmt.Printf("Build %s  %s  %s\n", result.ID, result.CommitSHA, result.Status)
	return result, nil
}

func storeTargets(action, choice string) ([]string, error) {
	if choice == "" {
		if action == "status" {
			choice = "both"
		} else if os.Getenv("NSGO_PLAY_SERVICE_ACCOUNT") == "" {
			choice = "apple"
		} else if os.Getenv("NSGO_APP_STORE_KEY") == "" {
			choice = "play"
		} else {
			choice = "both"
		}
	}
	switch choice {
	case "apple":
		return []string{"ios"}, nil
	case "play":
		return []string{"android_arm64"}, nil
	case "both":
		return []string{"ios", "android_arm64"}, nil
	default:
		return nil, errors.New("choose apple, play or both")
	}
}
