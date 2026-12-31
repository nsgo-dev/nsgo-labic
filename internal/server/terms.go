package server

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// termsPending reports whether the person has to accept the current version of the terms. A server without a version asks for nothing.
func (s *Server) termsPending(ctx context.Context, user store.User) (bool, error) {
	version := s.cfg.Builds.TermsVersion
	if version == "" {
		return false, nil
	}
	accepted, err := s.store.TermsAcceptances(ctx, user.ID)
	for _, a := range accepted {
		if a.Place == store.TermsAtSignIn && a.Version == version {
			return false, err
		}
	}
	return true, err
}

// termsAccepted lets a page request through when the person accepted the current version, and leads to it otherwise.
func (s *Server) termsAccepted(w http.ResponseWriter, r *http.Request, user store.User) bool {
	pending, err := s.termsPending(r.Context(), user)
	switch {
	case err != nil:
		s.buildFailure(w, r, "Could not load your account. Try again.", err)
	case !pending:
		return true
	case r.Method == http.MethodGet:
		http.Redirect(w, r, "/terms", http.StatusSeeOther)
	default:
		refused := refuse(cloudapi.CodeTermsRequired, "The terms have changed. Nothing was saved.")
		s.failWith(w, r, refused.Status, refused.Message, s.fixFor(refused, ""))
	}
	return false
}

// acceptTerms records an acceptance. version is the one that the page showed, which must still be the current one.
func (s *Server) acceptTerms(ctx context.Context, user store.User, version string, agreed bool, place string, workspaceID int64) error {
	current := s.cfg.Builds.TermsVersion
	if current == "" {
		return nil
	}
	if !agreed {
		return refuse(cloudapi.CodeTermsRequired, "Accept the terms and the privacy policy to go on.")
	}
	if version != current {
		return refuse(cloudapi.CodeTermsRequired, "The terms have changed since you opened the page. Read them again.")
	}
	return s.store.AcceptTerms(ctx, store.TermsAcceptance{UserID: user.ID, Version: current, Place: place, WorkspaceID: workspaceID, AcceptedAt: s.now()})
}

// acceptAtCheckout records what the buyer accepted in the form of a purchase.
func (s *Server) acceptAtCheckout(r *http.Request, user store.User, workspace store.Membership) error {
	return s.acceptTerms(r.Context(), user, r.PostFormValue("terms_version"), r.PostFormValue("accept") == "yes", store.TermsAtCheckout, workspace.ID)
}

type termsView struct {
	Version string
	// Again is set for a person who accepted another version before.
	Again bool
	Form  formState
}

func (s *Server) handleTermsPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	pending, err := s.termsPending(r.Context(), user)
	if err != nil {
		s.buildFailure(w, r, "Could not load your account. Try again.", err)
		return
	}
	if !pending {
		http.Redirect(w, r, s.firstPage(r.Context(), user), http.StatusSeeOther)
		return
	}
	s.renderTerms(w, r, user, formState{})
}

func (s *Server) renderTerms(w http.ResponseWriter, r *http.Request, user store.User, form formState) {
	accepted, err := s.store.TermsAcceptances(r.Context(), user.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your account. Try again.", err)
		return
	}
	s.render(w, r, "terms", pageData{
		Status: form.status(), User: &user, CSRF: s.ensureCSRF(w, r),
		TermsPage: &termsView{Version: s.cfg.Builds.TermsVersion, Again: len(accepted) > 0, Form: form},
	})
}

func (s *Server) handleAcceptTerms(w http.ResponseWriter, r *http.Request) {
	user, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	err := s.acceptTerms(r.Context(), user, r.PostFormValue("version"), r.PostFormValue("accept") == "yes", store.TermsAtSignIn, 0)
	if form, refused := s.refusedForm(r, "terms", "terms", "", err); refused {
		form.Fix = pageLink{}
		s.renderTerms(w, r, user, form)
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not save your answer. Try again.", err)
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "terms_accepted", s.cfg.Builds.TermsVersion); err != nil {
		slog.Warn("audit terms failed", "error", err)
	}
	page := s.signInReturn(w, r)
	if page == "" {
		page = s.firstPage(r.Context(), user)
	}
	http.Redirect(w, r, page, http.StatusSeeOther)
}
