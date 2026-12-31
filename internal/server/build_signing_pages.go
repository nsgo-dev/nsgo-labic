package server

import (
	"encoding/json"
	"net/http"
	"slices"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// scopeForm reads which builds get a value from a form.
func scopeForm(r *http.Request) signing.Scope {
	// The form is parsed by now, because the CSRF token was in it.
	return signing.Scope{Systems: r.PostForm["systems"], Packages: r.PostFormValue("packages")}
}

func (s *Server) handleSetSecretScope(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.setSecretScope(r.Context(), user, workspace, r.PathValue("id"), scopeForm(r)); err != nil {
		s.refuseSigning(w, r, user, workspace, "scope-"+r.PathValue("id"), err)
		return
	}
	http.Redirect(w, r, signingPage(r), http.StatusSeeOther)
}

// scopeView is the choice of builds in a form.
type scopeView struct{ signing.Scope }

func (v scopeView) All() []signing.System { return signing.Systems }

func (v scopeView) Has(system string) bool { return slices.Contains(v.Systems, system) }

// NewScope is the choice in the form of a new value.
func (v *signingView) NewScope() scopeView {
	if v.Form.Refused == nil || v.Form.ID != "secret" {
		return scopeView{}
	}
	return scopeView{signing.Scope{Systems: v.Form.values["systems"], Packages: v.Form.values.Get("packages")}}
}

// SuggestedScopes is what the script of the form proposes by the name of a variable, as JSON.
func (v *signingView) SuggestedScopes() (string, error) {
	out, err := json.Marshal(signing.Suggested)
	return string(out), err
}

// Custom reports whether the customer named the value and chooses the builds that get it.
func (r repoSecret) Custom() bool { return r.Kind == signing.Variable || r.Kind == signing.File }

// Everywhere reports whether every build gets the value, because it was saved before there was a choice.
func (r repoSecret) Everywhere() bool { return r.Custom() && r.Scope.Systems == nil }

// Unused reports whether only the delivery to a store reads the variable, which no build does.
func (r repoSecret) Unused() bool { return r.Kind == signing.Variable && signing.ForDelivery(r.Name) }

// ScopeForm is the id of the form that changes which builds get the value.
func (r repoSecret) ScopeForm() string { return "scope-" + apiID(r.ID) }

// Choice proposes a scope for a value without one.
func (r repoSecret) Choice() scopeView {
	if r.Everywhere() {
		return scopeView{signing.Suggested[r.Name]}
	}
	return scopeView{r.Scope}
}

// SigningText says how the build signs, for a table.
func (b buildRow) SigningText() string {
	switch b.Signing {
	case "":
		return "-"
	case cloudapi.SigningSigned:
		// Only a build that succeeded has signed anything.
		if b.Status != cloudapi.BuildSucceeded {
			return "has credentials"
		}
		return "signed"
	case cloudapi.SigningNotNeeded:
		return "not needed"
	}
	return "no credentials"
}

// UnsignedText says why the build has no credentials to sign with. It does not say that the packages are unsigned, because a command of the customer can sign them too.
func (b buildRow) UnsignedText() string {
	switch b.Signing {
	case cloudapi.SigningMissing:
		return "Credentials are missing"
	case cloudapi.SigningExpired:
		return "A credential has expired"
	case cloudapi.SigningRefNotAllowed:
		return "This branch, tag or commit may not sign"
	case cloudapi.SigningPlanRequired:
		return "Needs a paid plan"
	}
	return ""
}

// docsURL returns the address of a section of the guides, which a server without a site has only on GitHub.
func (s *Server) docsURL(page, section string) string {
	if s.cfg.Builds.Site != "" {
		return "/docs/" + page + "#" + section
	}
	return "https://github.com/nsgo-dev/nsgo-labic/blob/main/docs/cloud/" + page + ".md#" + section
}
