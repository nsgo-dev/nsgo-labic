package server

import (
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var releaseLocale = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z]{2,4})?$`)

func validStoreID(id, target string) bool {
	if len(id) > 255 || !strings.Contains(id, ".") {
		return false
	}
	for _, part := range strings.Split(id, ".") {
		if part == "" {
			return false
		}
		for i, c := range part {
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
				continue
			}
			if target == "android_arm64" && i == 0 {
				return false
			}
			if c >= '0' && c <= '9' || target == "ios" && c == '-' || target == "android_arm64" && c == '_' {
				continue
			}
			return false
		}
	}
	return true
}

func (s *Server) handleEnableRelease(w http.ResponseWriter, r *http.Request) {
	user, ws, ok := s.workspaceUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	if err := s.enableRelease(r, user, ws); err != nil {
		s.refuseOnTriggers(w, r, user, ws, "publish", "Could not enable automatic publishing.", err)
		return
	}
	http.Redirect(w, r, "/releases", http.StatusSeeOther)
}

func (s *Server) enableRelease(r *http.Request, user store.User, ws store.Membership) error {
	ctx := r.Context()
	invalid := func(msg string) error { return refuse(cloudapi.CodeInvalidField, msg) }
	if ws.Role != store.RoleOwner || !s.cfg.Builds.PublishesIn(ws.ID) || s.buildVault == nil {
		return refuse(cloudapi.CodeForbiddenRole, "Store publishing is not enabled.")
	}
	if r.PostFormValue("confirm") != "release" {
		return invalid("Confirm that approved versions may go live automatically.")
	}
	plan := plans.ForWorkspace(ws.Workspace)
	if !plan.Signing {
		return refuse(cloudapi.CodePlanRequired, "Store releases require a plan with signing.")
	}
	repo, access, err := s.buildRepository(ctx, user.ID, ws.ID, idOf(r.PostFormValue("repository")))
	if err != nil {
		return err
	}
	if access < githubclient.Write {
		return refuse(cloudapi.CodeForbiddenRole, "Publishing requires write access to the repository.")
	}
	available, err := s.buildTargets(ctx, ws)
	if err != nil {
		return err
	}
	var triggers []store.BuildTrigger
	for _, target := range []string{"ios", "android_arm64"} {
		id := strings.TrimSpace(r.PostFormValue(target + "_id"))
		file, _, err := r.FormFile(target + "_key")
		if id == "" && errors.Is(err, http.ErrMissingFile) {
			continue
		}
		if err != nil {
			return invalid("Choose a JSON key for each selected store.")
		}
		defer file.Close()
		if !validStoreID(id, target) {
			return invalid("Check the bundle ID or package name for the selected store.")
		}
		data, err := io.ReadAll(io.LimitReader(file, 65537))
		if err != nil || len(data) > 65536 {
			return invalid("Choose a JSON key of at most 64 KiB.")
		}
		key, err := publish.NormalizeKey(target, data)
		if err != nil {
			return invalid(err.Error())
		}
		auth := publish.Authorization{Key: key}
		if target == "ios" {
			auth.Notes = strings.TrimSpace(r.PostFormValue("notes"))
			auth.Locale = r.PostFormValue("locale")
			if auth.Notes == "" || len(auth.Notes) > 4000 || !releaseLocale.MatchString(auth.Locale) {
				return invalid("Enter the primary App Store locale and release notes.")
			}
		}
		in := cloudapi.StartBuild{AppDir: r.PostFormValue("app_dir"), Target: target, Channel: channelStore, Signing: cloudapi.SigningRequired, Pool: cloudapi.Pool(r.PostFormValue(target + "_pool"))}
		b, err := buildRequest(in)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(available, func(v cloudapi.Target) bool { return v.ID == target && slices.Contains(v.Pools, cloudapi.Pool(b.Pool)) }) {
			return invalid("No build host is available for " + target + ". Check the selected pool.")
		}
		t := store.BuildTrigger{WorkspaceID: ws.ID, RepositoryGitHubID: repo.GitHubID, UserID: user.ID, CreatedBy: user.Login, RefKind: store.RefTag, Pattern: "v*", AppDir: b.AppDir, Target: target, Channel: b.Channel, Pool: b.Pool, CreatedAt: s.now(), SigningPolicy: b.SigningPolicy, StoreApp: id}
		switch r.PostFormValue("tag_scope") {
		case "":
		case "directory":
			if b.AppDir == "." || !validRef(b.AppDir+"/v1.2.3") {
				return invalid("Choose a subdirectory that can prefix a Git tag.")
			}
			t.Pattern = b.AppDir + "/v*"
		default:
			return invalid("Choose a valid tag scope.")
		}
		if !s.canPublish(t) {
			return refuse(cloudapi.CodeForbiddenRole, "No publisher is configured for this project and tag scope.")
		}
		t.PublishKey, err = auth.Seal(ctx, s.buildVault, t)
		if err != nil {
			return err
		}
		triggers = append(triggers, t)
	}
	if len(triggers) == 0 {
		return invalid("Connect at least one store.")
	}
	all, err := s.store.BuildTriggers(ctx, ws.ID)
	if err != nil {
		return err
	}
	if len(all)+len(triggers) > maxTriggers {
		return refuse(cloudapi.CodeLimitReached, "Remove an unused trigger before connecting another store.")
	}
	if err = s.store.CreateBuildTriggers(ctx, triggers); errors.Is(err, store.ErrConflict) {
		return refuse(cloudapi.CodeAlreadyExists, "A matching tag trigger already exists. Remove it before enabling publishing.")
	} else if err != nil {
		return err
	}
	for _, t := range triggers {
		s.auditWorkspace(ctx, ws.ID, user.Login, "store_release_enabled", repo.FullName+" "+t.Target+" "+t.StoreApp)
	}
	return nil
}

func publicationLabel(status string) string {
	switch status {
	case "waiting_for_review":
		return "Waiting for review"
	case "in_review":
		return "In review"
	case "rejected":
		return "Review rejected"
	case "action_required":
		return "Action required"
	case "awaiting_release":
		return "Approved · Waiting for release"
	case "releasing":
		return "Preparing distribution"
	case "released":
		return "Published"
	case "superseded":
		return "Replaced by a newer version"

	case "upload_pending":
		return "Waiting to upload"
	case "uploading":
		return "Uploading to Apple"
	case "uploaded":
		return "Uploaded to Apple"
	case "pending":
		return "Waiting for publisher"
	case "submitting":
		return "Submitting for review"
	case "submitted":
		return "Submitted for review"
	case "unknown":
		return "Check submission in store console"
	case "stopped":
		return "Publishing stopped"
	case "duplicate":
		return "Already attempted"
	default:
		return "Package or authorization needs attention"
	}
}
