package server

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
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

// signingRepository returns the repository of a request to change signing. It checks the member's role and the plan.
func (s *Server) signingRepository(ctx context.Context, user store.User, workspace store.Membership, id string) (store.WorkspaceRepository, error) {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return store.WorkspaceRepository{}, err
	}
	if !plans.ForWorkspace(workspace.Workspace).Signing {
		return store.WorkspaceRepository{}, refuse(cloudapi.CodePlanRequired, "Signing needs a paid plan.")
	}
	repo, _, err := s.buildRepository(ctx, user.ID, workspace.ID, idOf(id))
	return repo, err
}

// saveSecret encrypts and stores a value and records it.
func (s *Server) saveSecret(ctx context.Context, user store.User, repo store.WorkspaceRepository, secret store.BuildSecret, value []byte) error {
	existing, err := s.store.BuildSecrets(ctx, repo.WorkspaceID, repo.GitHubID)
	if err != nil {
		return err
	}
	replaces := slices.ContainsFunc(existing, func(e store.BuildSecret) bool { return e.Kind == secret.Kind && e.Name == secret.Name })
	if !replaces && len(existing) >= maxSecretsPerRepo {
		return refuse(cloudapi.CodeLimitReached, "This repository has the most signing credentials allowed.")
	}
	secret.WorkspaceID, secret.RepositoryGitHubID, secret.UpdatedAt = repo.WorkspaceID, repo.GitHubID, s.now()
	if secret, err = sealSecret(ctx, s.buildVault, secret, value); err != nil {
		return err
	}
	if err := s.store.SetBuildSecret(ctx, secret); err != nil {
		return err
	}
	s.auditWorkspace(ctx, repo.WorkspaceID, user.Login, "build_secret_saved", repo.FullName+" "+secretLabel(secret))
	return nil
}

// setBuildSecret saves a variable or a file for the builds of a repository.
func (s *Server) setBuildSecret(ctx context.Context, user store.User, workspace store.Membership, repositoryID string, secret store.BuildSecret, text string) error {
	repo, err := s.signingRepository(ctx, user, workspace, repositoryID)
	if err != nil {
		return err
	}
	value := []byte(text)
	switch secret.Kind {
	case buildrunner.SecretEnv:
		if !secretEnvPattern.MatchString(secret.Name) {
			return refuseField(cloudapi.CodeInvalidField, "name", "A variable name starts with NSGO_ and uses capital letters, digits and underscores.")
		}
	case buildrunner.SecretFile:
		if !validRepoPath(secret.Name) {
			return refuseField(cloudapi.CodeInvalidField, "name", "Enter a file path inside the repository, such as assets/codesign.pfx.")
		}
		if value, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(text), "")); err != nil {
			return refuseField(cloudapi.CodeInvalidField, "value", "File contents must be base64.")
		}
	default:
		return refuseField(cloudapi.CodeInvalidField, "kind", "Choose a variable or a file.")
	}
	if !secret.Scope.Valid() {
		return refuseField(cloudapi.CodeInvalidField, "systems", "Choose the targets whose builds need the value.")
	}
	if len(value) == 0 || len(value) > maxSecretBytes || strings.Contains(string(value), "\x00") && secret.Kind == buildrunner.SecretEnv {
		return refuseField(cloudapi.CodeInvalidField, "value", "The value must be between 1 byte and 64 KiB.")
	}
	if len(strings.TrimSpace(string(value))) < buildrunner.MinSecret {
		secret.Detail = secret.Name + ", too short to hide in logs"
	}
	return s.saveSecret(ctx, user, repo, secret, value)
}

// setSecretScope changes which builds get a variable or file.
func (s *Server) setSecretScope(ctx context.Context, user store.User, workspace store.Membership, id string, scope signing.Scope) error {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return err
	}
	if !scope.Valid() {
		return refuseField(cloudapi.CodeInvalidField, "systems", "Choose the targets whose builds need the value.")
	}
	secret, err := s.store.SetBuildSecretScope(ctx, workspace.ID, idOf(id), scope)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That value does not exist.")
	}
	if err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "build_secret_targets_changed", secretLabel(secret)+": "+scope.String())
	return nil
}

func (s *Server) deleteBuildSecret(ctx context.Context, user store.User, workspace store.Membership, id string) error {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return err
	}
	secret, err := s.store.DeleteBuildSecret(ctx, workspace.ID, idOf(id))
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That secret does not exist.")
	}
	if err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "build_secret_deleted", secretLabel(secret))
	return nil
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
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	credential := signing.Credential{
		Kind: r.PostFormValue("kind"), Name: r.PostFormValue("role"),
		Password: r.PostFormValue("password"), KeyPassword: r.PostFormValue("key_password"), Alias: strings.TrimSpace(r.PostFormValue("alias")),
		KeyID: strings.TrimSpace(r.PostFormValue("key_id")), Issuer: strings.TrimSpace(r.PostFormValue("issuer")),
	}
	if file, _, err := r.FormFile("file"); err == nil {
		defer file.Close()
		if credential.File, err = io.ReadAll(io.LimitReader(file, maxSecretBytes+1)); err != nil {
			credential.File = nil
		}
	}
	if err := s.setCredential(r.Context(), user, workspace, r.PostFormValue("repository"), credential); err != nil {
		s.refuseSigning(w, r, user, workspace, credential.Kind, err)
		return
	}
	http.Redirect(w, r, signingPage(r), http.StatusSeeOther)
}

// setCredential checks a certificate, profile, key or keystore and saves it.
func (s *Server) setCredential(ctx context.Context, user store.User, workspace store.Membership, repositoryID string, credential signing.Credential) error {
	repo, err := s.signingRepository(ctx, user, workspace, repositoryID)
	if err != nil {
		return err
	}
	if len(credential.File) == 0 {
		return refuseField(cloudapi.CodeInvalidField, "file", "Choose a file.")
	}
	if len(credential.File) > maxSecretBytes {
		return refuseField(cloudapi.CodeInvalidField, "file", "The file must be at most 64 KiB.")
	}
	info, err := signing.Inspect(&credential, s.now())
	if err != nil {
		return refuseField(cloudapi.CodeInvalidField, "file", err.Error())
	}
	value, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	secret := store.BuildSecret{Kind: credential.Kind, Name: credential.Name, Detail: info.Detail}
	if !info.Expires.IsZero() {
		secret.ExpiresAt = &info.Expires
	}
	return s.saveSecret(ctx, user, repo, secret, value)
}

func (s *Server) handleSetSigningRules(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.setSigningRules(r.Context(), user, workspace, r.PostFormValue("repository"), r.PostFormValue("branches"), r.PostFormValue("tags")); err != nil {
		s.refuseSigning(w, r, user, workspace, "signing-refs", err)
		return
	}
	http.Redirect(w, r, signingPage(r), http.StatusSeeOther)
}

func (s *Server) handlePauseSigning(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.pauseSigning(r.Context(), user, workspace, r.PostFormValue("paused") == "true"); err != nil {
		s.refuseSigning(w, r, user, workspace, "signing-pause", err)
		return
	}
	http.Redirect(w, r, signingPage(r), http.StatusSeeOther)
}

// setSigningRules replaces the branches and tags of a repository that may sign. Commas or spaces separate the names.
func (s *Server) setSigningRules(ctx context.Context, user store.User, workspace store.Membership, repositoryID, branches, tags string) error {
	repo, err := s.signingRepository(ctx, user, workspace, repositoryID)
	if err != nil {
		return err
	}
	rules, names := []store.SigningRule{}, []string{}
	for _, field := range []struct{ name, kind, text string }{{"branches", store.RefBranch, branches}, {"tags", store.RefTag, tags}} {
		patterns := strings.Fields(strings.ReplaceAll(field.text, ",", " "))
		slices.Sort(patterns)
		for _, pattern := range slices.Compact(patterns) {
			if _, err := path.Match(pattern, ""); err != nil || !signingRefPattern.MatchString(pattern) {
				return refuseField(cloudapi.CodeInvalidField, field.name, "Enter names of branches and tags, such as main and v*.")
			}
			rules, names = append(rules, store.SigningRule{RefKind: field.kind, Pattern: pattern}), append(names, field.kind+" "+pattern)
		}
		if len(rules) > maxSigningRules {
			return refuseField(cloudapi.CodeInvalidField, field.name, "Enter at most 20 names of branches and tags.")
		}
	}
	if err := s.store.SetSigningRules(ctx, workspace.ID, repo.GitHubID, rules); err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "build_signing_refs_changed", repo.FullName+" "+cmp.Or(strings.Join(names, ", "), "none"))
	return nil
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

// signingPlan is how a build signs, before anything is decrypted.
type signingPlan struct {
	state cloudapi.SigningState
	// problem says why the packages will not be signed, or is empty.
	problem string
	// blocked says why the build gets no credentials although the repository has some for it.
	blocked string
	secrets []store.BuildSecret
	azure   bool
}

// planSigning chooses what the build may use. The plan is given, because a downgrade after queueing stops the use of secrets.
func (s *Server) planSigning(ctx context.Context, build store.Build, plan plans.Plan) (signingPlan, error) {
	if !plan.Signing {
		out := signingPlan{state: signing.Choose(nil, build.Target, build.Channel, s.now()).State}
		if out.state != cloudapi.SigningNotNeeded {
			out.state, out.problem = cloudapi.SigningPlanRequired, "signing needs a paid plan."
		}
		return out, nil
	}
	secrets, err := s.store.BuildSecrets(ctx, build.WorkspaceID, build.RepositoryGitHubID)
	if err != nil {
		return signingPlan{}, err
	}
	saved := make([]signing.Saved, len(secrets))
	for i, secret := range secrets {
		saved[i] = signing.Saved{Kind: secret.Kind, Name: secret.Name, Scope: secret.Scope, ExpiresAt: secret.ExpiresAt}
	}
	choice := signing.Choose(saved, build.Target, build.Channel, s.now())
	out := signingPlan{state: choice.State, azure: choice.Azure}
	if choice.Missing != "" {
		out.problem = "save " + choice.Missing + " on the Signing page."
	}
	if len(choice.Deliver) == 0 {
		return out, nil
	}
	rules, err := s.store.SigningRules(ctx, build.WorkspaceID)
	if err != nil {
		return signingPlan{}, err
	}
	if out.blocked = signingBlock(repositoryRules(rules, build.RepositoryGitHubID), build); out.blocked != "" {
		if out.state == cloudapi.SigningSigned {
			out.state, out.problem = cloudapi.SigningRefNotAllowed, out.blocked
		}
		return out, nil
	}
	for _, i := range choice.Deliver {
		out.secrets = append(out.secrets, secrets[i])
	}
	return out, nil
}

// signingBlock says why the ref of a build may not sign, or returns an empty string.
func signingBlock(rules []store.SigningRule, build store.Build) string {
	switch {
	case len(rules) == 0:
		return "no branch or tag of this repository may sign. Choose them on the Signing page."
	case build.RefKind == "":
		return build.Ref + " is not the name of a branch or tag."
	case !signingAllowed(rules, build.RefKind, build.Ref):
		return fmt.Sprintf("the %s %s may not sign.", build.RefKind, build.Ref)
	}
	return ""
}

// refusal returns nil for a build that can go on. A store refuses unsigned packages, so a build for one stops unless someone asked for the packages anyway.
func (p signingPlan) refusal(build store.Build) *cloudapi.Error {
	required := build.SigningPolicy == cloudapi.SigningRequired || build.SigningPolicy == "" && build.Channel == channelStore
	if p.problem == "" || !required {
		return nil
	}
	code := cloudapi.CodeSigningRequired
	if p.state == cloudapi.SigningPlanRequired {
		code = cloudapi.CodePlanRequired
	}
	return refuseField(code, "signing", "The packages cannot be signed: "+p.problem+" To build them without your signature, choose that signing is not required.")
}

// signedWith describes the credentials that sign the packages.
func (p signingPlan) signedWith() []string {
	if p.state != cloudapi.SigningSigned {
		return nil
	}
	return p.credentials()
}

// credentials describes what the plan has of the repository's credentials, also when it is not enough to sign.
func (p signingPlan) credentials() []string {
	var out []string
	for _, secret := range p.secrets {
		if secret.Kind != signing.Variable && secret.Kind != signing.File {
			out = append(out, repoSecret{BuildSecret: secret}.Label()+": "+secret.Detail)
		}
	}
	if p.azure {
		out = append(out, "Azure Artifact Signing")
	}
	return out
}

// addSigning puts the credentials of the plan into the specification and returns their names.
func (s *Server) addSigning(ctx context.Context, plan signingPlan, spec *buildrunner.Spec) (used []string, err error) {
	switch {
	case plan.blocked != "":
		spec.Notes = append(spec.Notes, "Signing credentials are not used: "+plan.blocked)
	case plan.problem != "":
		spec.Notes = append(spec.Notes, "No saved credentials sign the packages: "+plan.problem)
	}
	opening, cancel := context.WithTimeout(ctx, signingTimeout)
	defer cancel()
	for _, secret := range plan.secrets {
		value, err := openSecret(opening, s.buildVault, secret)
		if err != nil {
			return nil, err
		}
		if secret.Kind == buildrunner.SecretEnv || secret.Kind == buildrunner.SecretFile {
			spec.Secrets = append(spec.Secrets, buildrunner.Secret{Kind: secret.Kind, Name: secret.Name, Value: value})
		} else {
			var credential signing.Credential
			if err := json.Unmarshal(value, &credential); err != nil {
				return nil, errors.New("a stored credential is not readable")
			}
			spec.Signing = append(spec.Signing, credential)
		}
		used = append(used, secretLabel(secret))
	}
	return used, nil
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
	authorizations, err := st.StoreAuthorizations(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, t := range authorizations {
		if _, err := publish.Open(ctx, vault, t); err != nil {
			return 0, 0, fmt.Errorf("release authorization %d: %w", t.ID, err)
		}
		var sealed secretbox.Sealed
		if err := json.Unmarshal([]byte(t.PublishKey), &sealed); err != nil {
			return 0, 0, err
		}
		if sealed.KeyID == "" {
			local++
		}
	}
	return len(secrets) + len(authorizations), local, nil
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
	authorizations, err := st.StoreAuthorizations(ctx)
	if err != nil {
		return len(secrets), err
	}
	for i, t := range authorizations {
		a, err := publish.Open(ctx, vault, t)
		if err != nil {
			return len(secrets) + i, err
		}
		replacement, err := a.Seal(ctx, vault, t)
		if err != nil {
			return len(secrets) + i, err
		}
		if err = st.ReplaceStoreAuthorization(ctx, t, replacement); err != nil {
			return len(secrets) + i, err
		}
	}
	return len(secrets) + len(authorizations), nil
}

// Expiring reports whether a credential expires within a month.
func (r repoSecret) Expiring() bool {
	return r.ExpiresAt != nil && time.Until(*r.ExpiresAt) < 30*24*time.Hour
}

// ends says whether a credential has to be replaced: soon, over or neither. An Android keystore goes on signing after its certificate has expired, and stores accept updates only from the same one.
func (r repoSecret) ends(now time.Time) string {
	switch {
	case r.ExpiresAt == nil || r.Kind == signing.AndroidKeystore:
		return ""
	case now.After(*r.ExpiresAt):
		return "over"
	case r.Expiring():
		return "soon"
	}
	return ""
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
