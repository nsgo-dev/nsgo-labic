package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"

	nsgoproject "github.com/nsgo-dev/nsgo/project"
	"go.yaml.in/yaml/v3"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (s *Server) apiConnectProject(r *http.Request, caller apiCaller, ws store.Membership) (any, error) {
	if err := requireRole(ws.Role, store.RoleOwner); err != nil {
		return nil, err
	}
	in, err := readAPI[cloudapi.ProjectRequest](r)
	if err != nil {
		return nil, err
	}
	if in.Target != "ios" && in.Target != "android_arm64" {
		return nil, refuseField(cloudapi.CodeInvalidField, "target", "Choose a store.")
	}
	if !plans.ForWorkspace(ws.Workspace).Signing || s.buildVault == nil {
		return nil, refuse(cloudapi.CodePlanRequired, "Signing is unavailable.")
	}
	if in.Commit == "" && (in.Publish != nil || in.Android != nil || in.Apple != nil) || in.Target == "ios" && in.Android != nil || in.Target != "ios" && in.Apple != nil {
		return nil, refuseField(cloudapi.CodeInvalidField, "commit", "Preview the project before authorizing it.")
	}
	ctx := r.Context()
	if in.Correction != nil {
		if in.UploadBuild != "" || in.Target != "ios" || in.RepositoryID != "" || in.AppDir != "" || in.Commit == "" || in.Publish != nil || in.Apple != nil || in.Android != nil || !in.Correction.Confirm || in.Correction.Build == "" || strings.TrimSpace(in.Correction.Notes) == "" || len([]rune(in.Correction.Notes)) > 4000 {
			return nil, refuseField(cloudapi.CodeInvalidField, "correction", "Confirm a rejected build and provide its updated review notes.")
		}
		return s.correctReview(ctx, caller, ws, in)
	}
	if in.UploadBuild != "" {
		if in.Target != "ios" || in.RepositoryID != "" || in.AppDir != "" || in.Commit == "" || in.Publish != nil || in.Apple != nil || in.Android != nil {
			return nil, refuseField(cloudapi.CodeInvalidField, "upload_build", "Choose one iOS candidate.")
		}
		return s.queueCandidate(ctx, caller, ws, in)
	}
	repo, access, err := s.readableRepository(ctx, caller.user.ID, ws.ID, idOf(in.RepositoryID), fieldRepository)
	if err != nil {
		return nil, err
	}
	if access < githubclient.Write {
		return nil, refuse(cloudapi.CodeForbiddenRole, "The app must belong to a repository you can write.")
	}
	out, err := s.projectAtHead(ctx, ws, repo, in)
	if err != nil {
		return nil, err
	}
	if in.Commit != "" && in.Commit != out.Commit {
		return nil, refuseField(cloudapi.CodeInvalidField, "commit", "Check the new revision.")
	}
	return s.connectProject(ctx, caller.user, repo, in, out)
}

// projectAtHead reads the actual project from GitHub. A client cannot supply a bundle ID, trigger pattern or machine pool.
func (s *Server) projectAtHead(ctx context.Context, ws store.Membership, repo store.WorkspaceRepository, in cloudapi.ProjectRequest) (cloudapi.Project, error) {
	var out cloudapi.Project
	b, err := buildRequest(cloudapi.StartBuild{AppDir: in.AppDir, Target: in.Target, Channel: channelStore})
	if err != nil {
		return out, err
	}
	available, err := s.buildTargets(ctx, ws)
	if err != nil {
		return out, err
	}
	for _, t := range available {
		if t.ID == in.Target && t.Store {
			out.Pool = cloudapi.PoolPlatform
			if slices.Contains(t.Pools, cloudapi.PoolSelf) {
				out.Pool = cloudapi.PoolSelf
			}
		}
	}
	if out.Pool == "" {
		return out, refuse(cloudapi.CodeTargetUnavailable, "No builder is available.")
	}
	b.Ref, b.RefKind = repo.DefaultBranch, store.RefBranch
	b, err = s.resolveBuildRef(ctx, repo, b)
	if err != nil {
		return out, err
	}
	name, raw, err := s.github.FirstFile(ctx, repo.InstallationGitHubID, repo.GitHubID, repo.FullName, b.CommitSHA, []string{path.Join(b.AppDir, projectFile)})
	if err != nil {
		return out, err
	}
	var project nsgoproject.Config
	if name == "" || len(raw) > 256<<10 || yaml.Unmarshal(raw, &project) != nil || !validStoreID(project.ID, in.Target) {
		return out, refuseField(cloudapi.CodeInvalidField, "app_dir", "Invalid NSGo project.")
	}
	out.Directory, out.Identifier, out.Commit = b.AppDir, project.ID, b.CommitSHA
	out.BuildNumber = project.BuildNumber
	out.PublishingAvailable = s.cfg.Builds.Publishes(ws.ID, repo.GitHubID, b.AppDir, in.Target, project.ID)
	out.Tag = path.Join(b.AppDir, "v"+project.Version)
	trigger := store.BuildTrigger{AppDir: b.AppDir, Pattern: path.Join(b.AppDir, "v*")}
	if strings.ContainsAny(project.Version, "/\\") || !validRef(out.Tag) || !signingRefPattern.MatchString(trigger.Pattern) || trigger.ReleaseVersion(out.Tag) == "" {
		return out, refuseField(cloudapi.CodeInvalidField, "version", "Invalid version tag.")
	}
	if in.Target == "ios" {
		out.Profiles = map[string]string{"ios": project.ID}
		if len(project.WidgetsOn("ios")) > 0 || project.LiveActivities.Enabled {
			out.Profiles["ios_widgets"] = project.ID + ".widgets"
		}
	}
	return out, nil
}

func (s *Server) connectProject(ctx context.Context, user store.User, repo store.WorkspaceRepository, in cloudapi.ProjectRequest, out cloudapi.Project) (cloudapi.Project, error) {
	w, id := repo.WorkspaceID, repo.GitHubID
	rules, err := s.store.SigningRules(ctx, w)
	if err != nil {
		return out, err
	}
	rules = repositoryRules(rules, id)
	all, err := s.store.BuildTriggers(ctx, w)
	if err != nil {
		return out, err
	}
	pattern := path.Join(out.Directory, "v*")
	for _, t := range all {
		if t.RepositoryGitHubID != id || t.Target != in.Target || t.AppDir != out.Directory || t.RefKind != store.RefTag || t.Pattern != pattern {
			continue
		}
		if t.StoreApp == out.Identifier && t.UserID == user.ID && t.Pool == store.BuildPool(out.Pool) {
			out.Automatic = out.PublishingAvailable
			continue
		}
		if in.Publish != nil {
			return out, refuse(cloudapi.CodeAlreadyExists, "The current trigger has different settings.")
		}
	}
	change := store.ProjectConnection{WorkspaceID: w, RepositoryGitHubID: id}
	if in.Publish != nil && !out.Automatic {
		if !out.PublishingAvailable {
			return out, refuse(cloudapi.CodeForbiddenRole, "Store publishing is disabled.")
		}
		if len(all) >= maxTriggers {
			return out, refuse(cloudapi.CodeLimitReached, "Too many triggers.")
		}
		key, err := publish.NormalizeKey(in.Target, in.Publish.Key)
		if err != nil {
			return out, refuseField(cloudapi.CodeInvalidField, "publish", "Invalid store authorization.")
		}
		auth := publish.Authorization{Key: key}
		if in.Target == "ios" {
			auth.Locale, auth.Notes = in.Publish.Locale, strings.TrimSpace(in.Publish.Notes)
			if !releaseLocale.MatchString(auth.Locale) || len(auth.Notes) == 0 || len(auth.Notes) > 4000 {
				return out, refuseField(cloudapi.CodeInvalidField, "notes", "Invalid release notes.")
			}
		}
		t := store.BuildTrigger{WorkspaceID: w, RepositoryGitHubID: id, UserID: user.ID, CreatedBy: user.Login, RefKind: store.RefTag, Pattern: pattern, AppDir: out.Directory, Target: in.Target, Channel: channelStore, Pool: store.BuildPool(out.Pool), CreatedAt: s.now(), SigningPolicy: cloudapi.SigningRequired, StoreApp: out.Identifier}
		t.PublishKey, err = auth.Seal(ctx, s.buildVault, t)
		if err != nil {
			return out, err
		}
		change.Trigger = &t
	}
	tag := out.Tag
	if in.Publish != nil || out.Automatic {
		tag = pattern
	}
	allowed := slices.ContainsFunc(rules, func(rule store.SigningRule) bool {
		return rule.RefKind == store.RefTag && (rule.Pattern == tag || rule.Pattern == pattern)
	})
	if !allowed {
		if len(rules) >= maxSigningRules {
			return out, refuse(cloudapi.CodeLimitReached, "Too many signing rules.")
		}
		change.Tag = tag
	}
	ready, err := s.projectKeys(ctx, repo, in, out, &change)
	if err != nil {
		return out, err
	}
	out.SigningAvailable = ready
	if len(change.Secrets) > 0 {
		for _, rule := range rules {
			if rule.RefKind != store.RefTag || rule.Pattern != pattern && rule.Pattern != out.Tag {
				return out, refuse(cloudapi.CodeAlreadyExists, "Existing signing rules would grant other refs access to this identity.")
			}
		}
	}
	if in.Commit == "" {
		out.Ready = ready && allowed
		return out, nil
	}
	if !ready {
		return out, refuseField(cloudapi.CodeInvalidField, "signing", "Missing store authorization.")
	}
	if len(change.Secrets) > 0 || change.Tag != "" || change.Trigger != nil {
		if err := s.store.SaveWorkspaceRepository(ctx, repo); err != nil {
			return out, err
		}
		err := s.store.ConnectProject(ctx, change)
		if errors.Is(err, store.ErrConflict) {
			return out, refuse(cloudapi.CodeAlreadyExists, "Project changed during setup.")
		}
		if err != nil {
			return out, err
		}
		s.auditWorkspace(ctx, w, user.Login, "project_connected", repo.FullName+" "+out.Directory+" "+in.Target+" "+tag)
	}
	out.Ready, out.Automatic = true, out.Automatic || change.Trigger != nil
	return out, nil
}

// projectKeys opens only the roles required by this project. Existing credentials stay in place, including when a request is replayed.
func (s *Server) projectKeys(ctx context.Context, repo store.WorkspaceRepository, in cloudapi.ProjectRequest, out cloudapi.Project, change *store.ProjectConnection) (bool, error) {
	saved, err := s.store.BuildSecrets(ctx, repo.WorkspaceID, repo.GitHubID)
	if err != nil {
		return false, err
	}
	invalid := func() error {
		return refuseField(cloudapi.CodeInvalidField, "signing", "The store identity does not match the project.")
	}
	load := func(c signing.Credential) (signing.Credential, error) {
		kind, name := c.Kind, c.Name
		for _, secret := range saved {
			if secret.Kind != kind || secret.Name != name {
				continue
			}
			data, err := openSecret(ctx, s.buildVault, secret)
			if err != nil {
				return c, err
			}
			var existing signing.Credential
			if err := json.Unmarshal(data, &existing); err != nil {
				return c, err
			}
			if _, err := signing.Inspect(&existing, s.now()); err != nil {
				return c, invalid()
			}
			return existing, nil
		}
		if len(c.File) == 0 {
			return c, nil
		}
		if len(c.File) > maxSecretBytes {
			return c, invalid()
		}
		info, err := signing.Inspect(&c, s.now())
		if err != nil || c.Kind != kind || c.Name != name {
			return c, invalid()
		}
		if len(saved)+len(change.Secrets) >= maxSecretsPerRepo {
			return c, refuse(cloudapi.CodeLimitReached, "Too many credentials.")
		}
		value, err := json.Marshal(c)
		if err != nil {
			return c, err
		}
		secret := store.BuildSecret{WorkspaceID: repo.WorkspaceID, RepositoryGitHubID: repo.GitHubID, Kind: kind, Name: name, Detail: info.Detail, UpdatedAt: s.now()}
		if !info.Expires.IsZero() {
			secret.ExpiresAt = &info.Expires
		}
		sealed, err := sealSecret(ctx, s.buildVault, secret, value)
		if err != nil {
			return c, err
		}
		change.Secrets = append(change.Secrets, sealed)
		return c, nil
	}
	if in.Target == "android_arm64" {
		key := signing.Credential{Kind: signing.AndroidKeystore, Name: signing.OnlyName}
		if a := in.Android; a != nil {
			key.File, key.Password, key.Alias, key.KeyPassword = a.File, a.Password, a.Alias, a.KeyPassword
		}
		key, err = load(key)
		return len(key.File) > 0, err
	}
	apple := in.Apple
	if apple == nil {
		apple = &cloudapi.AppleSigning{}
	}
	cert, err := load(signing.Credential{Kind: signing.AppleCertificate, Name: signing.Distribution, File: apple.Certificate, Password: apple.Password})
	if err != nil || len(cert.File) == 0 {
		return false, err
	}
	profiles := map[string]signing.Credential{}
	for role := range out.Profiles {
		p, err := load(signing.Credential{Kind: signing.AppleProfile, Name: role, File: apple.Profiles[role]})
		if err != nil || len(p.File) == 0 {
			return false, err
		}
		profiles[role] = p
	}
	if err := signing.MatchDistribution(cert, profiles, out.Profiles, s.now()); err != nil {
		return false, invalid()
	}
	return true, nil
}

// Resolve the release connection from the signed build. A client cannot choose the store, package or publisher.
func (s *Server) queueCandidate(ctx context.Context, caller apiCaller, ws store.Membership, in cloudapi.ProjectRequest) (cloudapi.Project, error) {
	var out cloudapi.Project
	b, _, err := s.memberBuild(ctx, caller.user, in.UploadBuild, store.RoleOwner)
	if err != nil {
		return out, err
	}
	if b.WorkspaceID != ws.ID || b.UserID != caller.user.ID || b.CommitSHA != in.Commit || b.Target != "ios" || b.OnPush || b.Channel != "store" || b.Signing != "signed" || b.SigningPolicy != "required" || b.Status != store.BuildSucceeded || b.RefKind != store.RefTag {
		return out, refuseField(cloudapi.CodeInvalidField, "upload_build", "Choose a signed iOS candidate.")
	}
	_, access, err := s.readableRepository(ctx, caller.user.ID, ws.ID, b.RepositoryGitHubID, fieldRepository)
	if err != nil {
		return out, err
	}
	if access < githubclient.Write {
		return out, refuse(cloudapi.CodeForbiddenRole, "Write access is required.")
	}
	triggers, err := s.store.BuildTriggers(ctx, ws.ID)
	if err != nil {
		return out, err
	}
	for _, tr := range triggers {
		if tr.UserID != b.UserID || tr.RepositoryGitHubID != b.RepositoryGitHubID || tr.AppDir != b.AppDir || tr.Target != b.Target || tr.Pool != b.Pool || tr.RefKind != store.RefTag || tr.StoreApp == "" || tr.PublishKey == "" {
			continue
		}
		if v, _ := tr.Candidate(b.Ref); v == "" {
			continue
		}
		if !slices.ContainsFunc(s.cfg.Builds.Publishers, func(p config.Publisher) bool {
			return p.Workspace == ws.ID && p.Repository == b.RepositoryGitHubID && p.Target == b.Target && p.Directory == b.AppDir && p.App == tr.StoreApp
		}) {
			continue
		}
		if b.Publication == "" {
			arts, e := s.store.BuildArtifacts(ctx, b.ID)
			if e != nil {
				return out, e
			}
			if _, e = publish.StoreArtifact(arts, "ios"); e != nil {
				return out, refuseField(cloudapi.CodeInvalidField, "upload_build", "The IPA has expired.")
			}
		}
		q, ok := s.store.(interface {
			QueueUpload(context.Context, store.Build, store.BuildTrigger) (string, error)
		})
		if !ok {
			break
		}
		state, e := q.QueueUpload(ctx, b, tr)
		if errors.Is(e, store.ErrConflict) {
			return out, refuse(cloudapi.CodeAlreadyExists, "Check the existing upload.")
		}
		if e != nil {
			return out, e
		}
		return cloudapi.Project{Identifier: tr.StoreApp, Commit: b.CommitSHA, Tag: b.Ref, Directory: b.AppDir, UploadState: state}, nil
	}
	return out, refuse(cloudapi.CodeTargetUnavailable, "Connect a dedicated iOS publisher.")
}
