package server

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// signingView is the page of the credentials that sign packages, for one repository at a time.
type signingView struct {
	Plan      plans.Plan
	Workspace cloudapi.Workspace
	Repos     []cloudapi.Repository
	// Repository is the chosen one. It is nil without repositories, and for members who may not manage signing.
	Repository *signingRepo
	Profiles   []signing.ProfileRole
	// AzureURL explains how to sign Windows packages in the cloud.
	AzureURL string
	// Form has what was typed into a refused form. Its ID is the kind of credential, secret, delete, signing-refs, signing-approval or signing-pause, or scope- with the id of the value.
	Form formState
}

// Above returns the refusal of a form that the page does not show, or nil. The other forms say it themselves.
func (v *signingView) Above() *formState {
	shown := []string{}
	if v.Repository != nil {
		if v.Plan.Signing {
			shown = append(shown, "signing-refs", "secret")
			for _, group := range v.Repository.Groups {
				for _, form := range group.Forms {
					shown = append(shown, form.Kind)
				}
			}
		}
		for _, value := range v.Repository.Values {
			shown = append(shown, value.ScopeForm())
		}
	}
	if v.Form.Refused == nil || slices.Contains(shown, v.Form.ID) {
		return nil
	}
	return &v.Form
}

// signingRepo is a repository with its signing credentials and rules.
type signingRepo struct {
	store.WorkspaceRepository
	// ID is the id of the repository in forms and addresses.
	ID    string
	Rules []store.SigningRule
	// Secrets are all that is stored, and Values those of them that the customer named.
	Secrets, Values []repoSecret
	Systems         []signingSystem
	// Groups have the credentials, those of Apple's systems together because they share them.
	Groups []signingGroup
}

// MaySign reports whether a branch or tag may sign. Without one, no build gets the credentials.
func (r signingRepo) MaySign() bool { return len(r.Rules) > 0 }

// Refs are the names of the branches or tags that may sign, as the form takes them.
func (r signingRepo) Refs(kind string) string {
	names := []string{}
	for _, rule := range r.Rules {
		if rule.RefKind == kind {
			names = append(names, rule.Pattern)
		}
	}
	return strings.Join(names, " ")
}

type repoSecret struct {
	store.BuildSecret
	Repository string
}

// signingSystem is whether the packages of a system would be signed. It comes from the choice that a build makes.
type signingSystem struct {
	// ID also names the tile, and Group is the one whose credentials sign. Target and Channel are the build that was asked about.
	ID, Name, Group, Target, Channel string
	State                            cloudapi.SigningState
	// Azure is set when Azure Artifact Signing signs.
	Azure bool
	// Uses are the stored credentials that sign, and Needs what is missing. The kind of a need names the form that adds it.
	Uses  []repoSecret
	Needs []signing.Need
}

// Ready reports whether the packages would be signed on a branch or tag that may sign.
func (s signingSystem) Ready() bool { return s.State == cloudapi.SigningSigned }

// Text says what the packages lack, in the few words that fit under a tile: Needs certificate and profile.
func (s signingSystem) Text() string {
	if s.Ready() {
		return "Ready"
	}
	counts, texts := map[string]int{}, []string{}
	for _, need := range s.Needs {
		noun := credentialNoun(need.Kind)
		if need.Expired {
			return strings.ToUpper(noun[:1]) + noun[1:] + " expired"
		}
		counts[noun]++
	}
	for _, noun := range []string{"keystore", "certificate", "profile"} {
		switch n := counts[noun]; {
		case n == 1:
			texts = append(texts, noun)
		case n > 1:
			texts = append(texts, strconv.Itoa(n)+" "+noun+"s")
		}
	}
	return "Needs " + strings.Join(texts, " and ")
}

// Expired reports whether a credential was there and has to be replaced.
func (s signingSystem) Expired() bool { return s.State == cloudapi.SigningExpired }

func credentialNoun(kind string) string {
	switch kind {
	case signing.AndroidKeystore:
		return "keystore"
	case signing.AppleProfile:
		return "profile"
	case signing.AppleAPIKey:
		return "key"
	}
	return "certificate"
}

// signingGroup is what one maker's systems sign with.
type signingGroup struct {
	// ID is the id of the row on the page, and Tile that of its tile.
	ID, Name, Tile string
	Stored         []storedCredential
	Missing        []missingCredential
	// Azure is set when Azure Artifact Signing signs instead of a stored credential.
	Azure bool
	// Forms add or replace a credential.
	Forms []credentialForm
}

// storedCredential is a credential with the packages that it signs.
type storedCredential struct {
	repoSecret
	// For names the packages, where the kind does not say it already.
	For string
	// Ends is soon or over for a credential that has to be replaced, or empty.
	Ends string
}

// missingCredential is what one or more packages need and nobody stored.
type missingCredential struct {
	Name, Kind, For string
	// OrKey is set when an App Store Connect key does as well.
	OrKey bool
}

// Noun is what the button adds.
func (m missingCredential) Noun() string { return credentialNoun(m.Kind) }

// credentialForm is a form in its group. Its id on the page is add-<Kind>.
type credentialForm struct {
	Kind, Label string
	// Offered is set when a missing or expiring credential has a button that opens the form, so that the form needs none of its own.
	Offered bool
}

// signingGroups are the rows of the page with the kinds of credentials that belong to them. A repository can have several of the Many kinds, and saving another of the rest replaces it.
var signingGroups = []struct {
	ID, Name, Tile string
	Kinds          []struct {
		ID, Label string
		Many      bool
	}
}{
	{"windows", "Windows", "windows", []struct {
		ID, Label string
		Many      bool
	}{{signing.WindowsCertificate, "Windows certificate", false}}},
	{"android", "Android", "android", []struct {
		ID, Label string
		Many      bool
	}{{signing.AndroidKeystore, "Android keystore", false}}},
	{"apple", "Apple", "ios", []struct {
		ID, Label string
		Many      bool
	}{{signing.AppleCertificate, "Apple certificate", true}, {signing.AppleProfile, "Provisioning profile", true}, {signing.AppleAPIKey, "App Store Connect key", false}}},
}

// groupsOf puts the credentials of a repository and what its packages lack into the rows of the page.
func groupsOf(repo signingRepo, now time.Time) []signingGroup {
	groups := []signingGroup{}
	for _, row := range signingGroups {
		group := signingGroup{ID: row.ID, Name: row.Name, Tile: row.Tile}
		// The names of the packages for each stored credential, and for each that is missing.
		uses, needs := map[int64][]string{}, map[string][]string{}
		for _, system := range repo.Systems {
			if system.Group != group.ID {
				continue
			}
			group.Azure = group.Azure || system.Azure
			for _, used := range system.Uses {
				uses[used.ID] = append(uses[used.ID], system.Name)
			}
			for _, need := range system.Needs {
				// One that has expired is among the stored ones, with a button to replace it.
				if at := slices.IndexFunc(repo.Secrets, func(r repoSecret) bool { return r.Kind == need.Kind && r.Name == need.Name }); at >= 0 {
					uses[repo.Secrets[at].ID] = append(uses[repo.Secrets[at].ID], system.Name)
					continue
				}
				if len(needs[need.Text]) == 0 {
					group.Missing = append(group.Missing, missingCredential{Name: need.Text, Kind: need.Kind, OrKey: need.Kind == signing.AppleProfile})
				}
				needs[need.Text] = append(needs[need.Text], system.Name)
			}
		}
		offered, has := map[string]bool{}, map[string]bool{}
		for i, missing := range group.Missing {
			group.Missing[i].Name, group.Missing[i].For = credentialTitle(missing.Name), strings.Join(needs[missing.Name], ", ")
			offered[missing.Kind] = true
			offered[signing.AppleAPIKey] = offered[signing.AppleAPIKey] || missing.OrKey
		}
		for _, kind := range row.Kinds {
			for _, secret := range repo.Secrets {
				if secret.Kind != kind.ID {
					continue
				}
				stored := storedCredential{repoSecret: secret, Ends: secret.ends(now)}
				if secret.Kind == signing.AppleCertificate || secret.Kind == signing.AppleAPIKey {
					stored.For = strings.Join(uses[secret.ID], ", ")
				}
				has[kind.ID], group.Stored = true, append(group.Stored, stored)
				offered[kind.ID] = offered[kind.ID] || stored.Ends != "" && !kind.Many
			}
			form := credentialForm{Kind: kind.ID, Label: kind.Label, Offered: offered[kind.ID]}
			if has[kind.ID] && !kind.Many {
				form.Label = "Replace the " + kind.Label
			}
			group.Forms = append(group.Forms, form)
		}
		groups = append(groups, group)
	}
	return groups
}

// credentialTitle turns what a need is called in a sentence, such as "an Android keystore", into the name of a row.
func credentialTitle(text string) string {
	text = strings.ReplaceAll(strings.TrimPrefix(strings.TrimPrefix(text, "an "), "a "), " or an ", " or ")
	return strings.ToUpper(text[:1]) + text[1:]
}

// signedPackages are the packages that need the customer's credentials.
var signedPackages = []signingSystem{
	{ID: "windows", Name: "Windows", Group: "windows", Target: "windows_x64"},
	{ID: "android", Name: "Android", Group: "android", Target: "android_arm64"},
	{ID: "macos", Name: "macOS", Group: "apple", Target: "macos_universal"},
	{ID: "macos", Name: "Mac App Store", Group: "apple", Target: "macos_universal", Channel: channelStore},
	{ID: "ios", Name: "iOS", Group: "apple", Target: "ios"},
	{ID: "tvos", Name: "tvOS", Group: "apple", Target: "tvos"},
	{ID: "watchos", Name: "watchOS", Group: "apple", Target: "watchos"},
}

// signingPage is where a form about signing leads after it was accepted: to the repository it was about.
func signingPage(r *http.Request) string {
	if id := idOf(r.PostFormValue("repository")); id > 0 {
		return "/signing?" + url.Values{"repository": {apiID(id)}}.Encode()
	}
	return "/signing"
}

// signingOf returns what a repository can sign.
func (s *Server) signingOf(repo store.WorkspaceRepository, secrets []store.BuildSecret, rules []store.SigningRule) signingRepo {
	out := signingRepo{WorkspaceRepository: repo, ID: apiID(repo.GitHubID), Rules: repositoryRules(rules, repo.GitHubID)}
	saved := []signing.Saved{}
	for _, secret := range secrets {
		secret.Ciphertext, secret.WrappedKey = nil, nil
		row := repoSecret{BuildSecret: secret, Repository: repo.FullName}
		out.Secrets = append(out.Secrets, row)
		if row.Custom() {
			out.Values = append(out.Values, row)
		}
		saved = append(saved, signing.Saved{Kind: secret.Kind, Name: secret.Name, Scope: secret.Scope, ExpiresAt: secret.ExpiresAt})
	}
	for _, system := range signedPackages {
		choice := signing.Choose(saved, system.Target, system.Channel, s.now())
		system.State, system.Needs, system.Azure = choice.State, choice.Needs, choice.Azure
		for _, at := range choice.Deliver {
			if !out.Secrets[at].Custom() {
				system.Uses = append(system.Uses, out.Secrets[at])
			}
		}
		out.Systems = append(out.Systems, system)
	}
	out.Groups = groupsOf(out, s.now())
	return out
}

func (s *Server) handleSigningPage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	s.renderSigning(w, r, user, workspace, formState{})
}

// refuseSigning shows a refused form of the page for signing again.
func (s *Server) refuseSigning(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, id string, err error) {
	if form, ok := s.refusedForm(r, "signing", id, workspace.Role, err); ok {
		s.renderSigning(w, r, user, workspace, form)
		return
	}
	s.buildFailure(w, r, "Could not change the signing credentials.", err)
}

func (s *Server) renderSigning(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, form formState) {
	ctx := r.Context()
	view := &signingView{
		Plan: plans.ForWorkspace(workspace.Workspace), Profiles: signing.Profiles, Form: form, AzureURL: s.docsURL("signing", "sign-windows-packages-with-azure"),
	}
	var err error
	if view.Workspace, err = s.workspaceDetail(ctx, workspace); err != nil {
		s.buildFailure(w, r, "Could not load your usage.", err)
		return
	}
	if view.Workspace.Rights.Manage {
		if err := s.loadSigning(ctx, view, user, workspace, r.FormValue("repository")); err != nil {
			s.buildFailure(w, r, "Could not load your signing credentials.", err)
			return
		}
	}
	s.allowGitHubRedirect(w)
	s.render(w, r, "signing", pageData{
		Status: form.status(), User: &user, ActiveNav: "signing", CSRF: s.ensureCSRF(w, r), SigningPage: view, BuildPause: s.buildPause(ctx),
	})
}

// loadSigning fills in the chosen repository. Without a choice, it is the first one that has credentials or rules, or the first of all.
func (s *Server) loadSigning(ctx context.Context, view *signingView, user store.User, workspace store.Membership, chosen string) error {
	repos, err := s.buildRepositories(ctx, user.ID, workspace.ID)
	if err != nil || len(repos) == 0 {
		return err
	}
	view.Repos = apiAll(repos, apiRepository)
	rules, err := s.store.SigningRules(ctx, workspace.ID)
	if err != nil {
		return err
	}
	at, secrets := slices.IndexFunc(repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == idOf(chosen) }), []store.BuildSecret(nil)
	if at >= 0 {
		if secrets, err = s.store.BuildSecrets(ctx, workspace.ID, repos[at].GitHubID); err != nil {
			return err
		}
	}
	for i := 0; at < 0 && i < len(repos); i++ {
		if secrets, err = s.store.BuildSecrets(ctx, workspace.ID, repos[i].GitHubID); err != nil {
			return err
		}
		if len(secrets) > 0 || len(repositoryRules(rules, repos[i].GitHubID)) > 0 {
			at = i
		}
	}
	at = max(at, 0)
	repo := s.signingOf(repos[at], secrets, rules)
	view.Repository = &repo
	return nil
}
