package server

import (
	"cmp"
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

const (
	maxSigningRules = 20
	// signingTimeout limits how long a runner that claims its build waits for the credentials to be opened.
	signingTimeout = 15 * time.Second
)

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
	if secret, err = sealSecret(ctx, s.buildVault, secret, value); err != nil {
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

// sealSecret returns the secret with an encrypted value.
func sealSecret(ctx context.Context, vault *secretbox.Vault, secret store.BuildSecret, value []byte) (store.BuildSecret, error) {
	sealed, err := vault.Seal(ctx, secretContext(secret), value)
	if err != nil {
		return secret, err
	}
	secret.Ciphertext, secret.KeyID, secret.WrappedKey = sealed.Ciphertext, sealed.KeyID, sealed.WrappedKey
	return secret, nil
}

func openSecret(ctx context.Context, vault *secretbox.Vault, secret store.BuildSecret) ([]byte, error) {
	return vault.Open(ctx, secretContext(secret), secretbox.Sealed{Ciphertext: secret.Ciphertext, KeyID: secret.KeyID, WrappedKey: secret.WrappedKey})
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

// handleSetSigningRules replaces the branches and tags of a repository that may sign.
func (s *Server) handleSetSigningRules(w http.ResponseWriter, r *http.Request) {
	user, workspace, repo, ok := s.signingRepository(w, r)
	if !ok {
		return
	}
	rules, names := []store.SigningRule{}, []string{}
	for _, field := range [][2]string{{"branches", store.RefBranch}, {"tags", store.RefTag}} {
		patterns := strings.Fields(strings.ReplaceAll(r.PostFormValue(field[0]), ",", " "))
		slices.Sort(patterns)
		for _, pattern := range slices.Compact(patterns) {
			if _, err := path.Match(pattern, ""); err != nil || !signingRefPattern.MatchString(pattern) {
				s.fail(w, r, http.StatusBadRequest, "Enter names of branches and tags, such as main and v*.")
				return
			}
			rules, names = append(rules, store.SigningRule{RefKind: field[1], Pattern: pattern}), append(names, field[1]+" "+pattern)
		}
	}
	if len(rules) > maxSigningRules {
		s.fail(w, r, http.StatusBadRequest, "Enter at most 20 names of branches and tags.")
		return
	}
	if err := s.store.SetSigningRules(r.Context(), workspace.ID, repo.GitHubID, rules); err != nil {
		s.buildFailure(w, r, "Could not save the branches and tags.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "build_signing_refs_changed", repo.FullName+" "+cmp.Or(strings.Join(names, ", "), "none"))
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}

func repositoryRules(rules []store.SigningRule, repositoryGitHubID int64) []store.SigningRule {
	return slices.DeleteFunc(slices.Clone(rules), func(r store.SigningRule) bool { return r.RepositoryGitHubID != repositoryGitHubID })
}

// signingAllowed reports whether a build of the ref may use credentials. A star
// does not match a slash.
func signingAllowed(rules []store.SigningRule, kind, ref string) bool {
	return slices.ContainsFunc(rules, func(rule store.SigningRule) bool {
		ok, err := path.Match(rule.Pattern, ref)
		return rule.RefKind == kind && ok && err == nil
	})
}

// addSigning puts the credentials that the build needs into its specification.
func (s *Server) addSigning(ctx context.Context, build store.Build, spec *buildrunner.Spec) error {
	secrets, err := s.store.BuildSecrets(ctx, build.WorkspaceID, build.RepositoryGitHubID)
	if err != nil {
		return err
	}
	secrets = slices.DeleteFunc(secrets, func(secret store.BuildSecret) bool {
		return !signing.Needed(secret.Kind, secret.Name, build.Target, build.Channel)
	})
	if len(secrets) == 0 {
		return nil
	}
	rules, err := s.store.SigningRules(ctx, build.WorkspaceID)
	if err != nil {
		return err
	}
	rules = repositoryRules(rules, build.RepositoryGitHubID)
	reason := ""
	switch {
	case len(rules) == 0:
		reason = "no branch or tag of this repository may sign. Choose them on the Builds page under Signing."
	case build.RefKind == "":
		reason = build.Ref + " is not the name of a branch or tag."
	case !signingAllowed(rules, build.RefKind, build.Ref):
		reason = fmt.Sprintf("the %s %s may not sign.", build.RefKind, build.Ref)
	}
	if reason != "" {
		spec.Notes = append(spec.Notes, "Signing credentials are not used: "+reason)
		return nil
	}
	opening, cancel := context.WithTimeout(ctx, signingTimeout)
	defer cancel()
	for _, secret := range secrets {
		value, err := openSecret(opening, s.buildVault, secret)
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

// CheckBuildSecrets opens every secret. It returns how many there are, and how many of them the key of the configuration sealed.
func CheckBuildSecrets(ctx context.Context, st store.Store, vault *secretbox.Vault) (count, local int, err error) {
	secrets, err := st.AllBuildSecrets(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, secret := range secrets {
		if _, err := openSecret(ctx, vault, secret); err != nil {
			return 0, 0, fmt.Errorf("credential %d: %w", secret.ID, err)
		}
		if secret.KeyID == "" {
			local++
		}
	}
	return len(secrets), local, nil
}

// RotateBuildSecrets encrypts every secret with the vault's current key and
// returns how many it handled. Each secret changes in one step, after its new
// form was opened again, so a run that stops leaves all of them readable and
// can be repeated.
func RotateBuildSecrets(ctx context.Context, st store.Store, vault *secretbox.Vault) (int, error) {
	secrets, err := st.AllBuildSecrets(ctx)
	if err != nil {
		return 0, err
	}
	for i, secret := range secrets {
		value, err := openSecret(ctx, vault, secret)
		if err != nil {
			return i, fmt.Errorf("credential %d: %w", secret.ID, err)
		}
		sealed, err := sealSecret(ctx, vault, secret, value)
		if err != nil {
			return i, fmt.Errorf("credential %d: %w", secret.ID, err)
		}
		if err := st.ReplaceBuildSecretCiphertext(ctx, secret.Ciphertext, sealed); err != nil {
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
