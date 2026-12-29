package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const maxSigningRefs = 20

var signingRefPattern = regexp.MustCompile(`^[A-Za-z0-9*?][A-Za-z0-9._/+*?-]{0,199}$`)

// signingRepository checks that the workspace may hold signing credentials and
// returns the repository the form names.
func (s *Server) signingRepository(w http.ResponseWriter, r *http.Request) (store.User, store.Membership, store.WorkspaceRepository, bool) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleAdmin)
	if !ok {
		return user, workspace, store.WorkspaceRepository{}, false
	}
	if !plans.ForWorkspace(workspace.Workspace).Signing {
		s.fail(w, r, http.StatusPaymentRequired, "Signing needs a paid plan.")
		return user, workspace, store.WorkspaceRepository{}, false
	}
	id, _ := strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
	repo, err := s.buildRepository(r.Context(), user.ID, workspace.ID, id)
	if err != nil {
		s.failRepository(w, r, err)
		return user, workspace, repo, false
	}
	return user, workspace, repo, true
}

// saveSecret encrypts and stores a value, records it and returns to the page.
func (s *Server) saveSecret(w http.ResponseWriter, r *http.Request, user store.User, repo store.WorkspaceRepository, secret store.BuildSecret, value []byte) {
	ctx := r.Context()
	existing, err := s.store.BuildSecrets(ctx, repo.WorkspaceID, repo.GitHubID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your signing credentials.", err)
		return
	}
	replaces := slices.ContainsFunc(existing, func(e store.BuildSecret) bool { return e.Kind == secret.Kind && e.Name == secret.Name })
	if !replaces && len(existing) >= maxSecretsPerRepo {
		s.fail(w, r, http.StatusBadRequest, "This repository has the most signing credentials allowed.")
		return
	}
	secret.WorkspaceID, secret.RepositoryGitHubID, secret.UpdatedAt = repo.WorkspaceID, repo.GitHubID, s.now()
	if secret.Ciphertext, err = s.buildBox.SealFor(secretContext(secret), value); err != nil {
		s.buildFailure(w, r, "Could not encrypt the value.", err)
		return
	}
	if err := s.store.SetBuildSecret(ctx, secret); err != nil {
		s.buildFailure(w, r, "Could not save the value.", err)
		return
	}
	s.auditWorkspace(ctx, repo.WorkspaceID, user.Login, "build_secret_saved", repo.FullName+" "+secretLabel(secret))
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}

func secretLabel(secret store.BuildSecret) string {
	if secret.Kind == buildrunner.SecretEnv || secret.Kind == buildrunner.SecretFile {
		return secret.Name
	}
	return secret.Kind + "/" + secret.Name
}

func (s *Server) handleSetCredential(w http.ResponseWriter, r *http.Request) {
	user, _, repo, ok := s.signingRepository(w, r)
	if !ok {
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Choose a file.")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSecretBytes+1))
	if err != nil || len(data) > maxSecretBytes {
		s.fail(w, r, http.StatusBadRequest, "The file must be at most 64 KiB.")
		return
	}
	credential := signing.Credential{
		Kind: r.PostFormValue("kind"), Name: r.PostFormValue("role"), File: data,
		Password: r.PostFormValue("password"), KeyPassword: r.PostFormValue("key_password"), Alias: strings.TrimSpace(r.PostFormValue("alias")),
		KeyID: strings.TrimSpace(r.PostFormValue("key_id")), Issuer: strings.TrimSpace(r.PostFormValue("issuer")),
	}
	info, err := signing.Inspect(&credential, s.now())
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, err.Error())
		return
	}
	value, err := json.Marshal(credential)
	if err != nil {
		s.buildFailure(w, r, "Could not save the credential.", err)
		return
	}
	secret := store.BuildSecret{Kind: credential.Kind, Name: credential.Name, Detail: info.Detail}
	if !info.Expires.IsZero() {
		secret.ExpiresAt = &info.Expires
	}
	s.saveSecret(w, r, user, repo, secret, value)
}

func (s *Server) handleSetSigningRefs(w http.ResponseWriter, r *http.Request) {
	user, workspace, repo, ok := s.signingRepository(w, r)
	if !ok {
		return
	}
	refs := strings.Fields(strings.ReplaceAll(r.PostFormValue("refs"), ",", " "))
	valid := func(ref string) bool {
		_, err := path.Match(ref, "")
		return err == nil && signingRefPattern.MatchString(ref)
	}
	if len(refs) > maxSigningRefs || slices.ContainsFunc(refs, func(ref string) bool { return !valid(ref) }) {
		s.fail(w, r, http.StatusBadRequest, "Enter up to 20 branch or tag names, such as main and v*.")
		return
	}
	value := strings.Join(refs, " ")
	if err := s.store.SetSigningRefs(r.Context(), workspace.ID, repo.GitHubID, value); err != nil {
		s.buildFailure(w, r, "Could not save the refs.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "build_signing_refs_changed", repo.FullName+" "+value)
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}

// signingAllowed reports whether a build of the ref may use credentials. A star
// does not match a slash.
func signingAllowed(patterns, ref string) bool {
	list := strings.Fields(patterns)
	return len(list) == 0 || slices.ContainsFunc(list, func(pattern string) bool {
		ok, err := path.Match(pattern, ref)
		return ok && err == nil
	})
}

// addSigning puts the credentials that the build needs into its specification.
func (s *Server) addSigning(ctx context.Context, build store.Build, spec *buildrunner.Spec) error {
	secrets, err := s.store.BuildSecrets(ctx, build.WorkspaceID, build.RepositoryGitHubID)
	if err != nil {
		return err
	}
	repos, err := s.store.WorkspaceRepositories(ctx, build.WorkspaceID)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == build.RepositoryGitHubID })
	if at < 0 || len(secrets) == 0 {
		return nil
	}
	if !signingAllowed(repos[at].SigningRefs, build.Ref) {
		spec.Notes = append(spec.Notes, fmt.Sprintf("Signing credentials are not used: %s is not a ref that may sign.", build.Ref))
		return nil
	}
	secrets = slices.DeleteFunc(secrets, func(secret store.BuildSecret) bool {
		return !signing.Needed(secret.Kind, secret.Name, build.Target, build.Channel)
	})
	if len(secrets) == 0 {
		return nil
	}
	// GitHub finds commits of forks and pull requests by id in the parent
	// repository too. Only people who can push make a branch or tag.
	pushed, err := s.github.IsBranchOrTag(ctx, build.InstallationGitHubID, build.RepositoryGitHubID, build.Repository, build.Ref)
	if err != nil {
		return err
	}
	if !pushed {
		spec.Notes = append(spec.Notes, fmt.Sprintf("Signing credentials are not used: %s is not the name of a branch or tag.", build.Ref))
		return nil
	}
	for _, secret := range secrets {
		value, err := s.buildBox.OpenFor(secretContext(secret), secret.Ciphertext)
		if err != nil {
			return err
		}
		if secret.Kind == buildrunner.SecretEnv || secret.Kind == buildrunner.SecretFile {
			spec.Secrets = append(spec.Secrets, buildrunner.Secret{Kind: secret.Kind, Name: secret.Name, Value: value})
		} else {
			var credential signing.Credential
			if err := json.Unmarshal(value, &credential); err != nil {
				return errors.New("a stored credential is not readable")
			}
			spec.Signing = append(spec.Signing, credential)
		}
		if secret.ExpiresAt != nil && s.now().After(*secret.ExpiresAt) {
			spec.Notes = append(spec.Notes, fmt.Sprintf("Warning: %s expired on %s.", secretLabel(secret), secret.ExpiresAt.UTC().Format("2006-01-02")))
		}
		s.auditWorkspace(ctx, build.WorkspaceID, platformActor, "build_secret_used", buildSubject(build.ID)+" "+secretLabel(secret))
	}
	return nil
}

// CheckBuildSecrets opens every secret with the box's keys and returns how many there are.
func CheckBuildSecrets(ctx context.Context, st store.Store, box *secretbox.Box) (int, error) {
	secrets, err := st.AllBuildSecrets(ctx)
	if err != nil {
		return 0, err
	}
	for _, secret := range secrets {
		if _, err := box.OpenFor(secretContext(secret), secret.Ciphertext); err != nil {
			return 0, fmt.Errorf("credential %d: %w", secret.ID, err)
		}
	}
	return len(secrets), nil
}

// RotateBuildSecrets encrypts every secret with the box's current key and
// returns how many it handled.
func RotateBuildSecrets(ctx context.Context, st store.Store, box *secretbox.Box) (int, error) {
	secrets, err := st.AllBuildSecrets(ctx)
	if err != nil {
		return 0, err
	}
	for i, secret := range secrets {
		value, err := box.OpenFor(secretContext(secret), secret.Ciphertext)
		if err != nil {
			return i, fmt.Errorf("credential %d: %w", secret.ID, err)
		}
		sealed, err := box.SealFor(secretContext(secret), value)
		if err != nil {
			return i, err
		}
		if err := st.ReplaceBuildSecretCiphertext(ctx, secret.ID, secret.Ciphertext, sealed); err != nil {
			return i, err
		}
	}
	return len(secrets), nil
}

// Expiring reports whether a credential expires within a month.
func (r repoSecret) Expiring() bool {
	return r.ExpiresAt != nil && time.Until(*r.ExpiresAt) < 30*24*time.Hour
}

// Label names the kind of credential on the page.
func (r repoSecret) Label() string {
	switch r.Kind {
	case signing.AppleCertificate:
		return "Apple certificate"
	case signing.AppleProfile:
		if role, ok := signing.LookupProfile(r.Name); ok {
			return "Profile: " + role.Label
		}
		return "Profile"
	case signing.AppleAPIKey:
		return "App Store Connect key"
	case signing.WindowsCertificate:
		return "Windows certificate"
	case signing.AndroidKeystore:
		return "Android keystore"
	case buildrunner.SecretFile:
		return "File"
	}
	return "Variable"
}
