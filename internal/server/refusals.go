package server

import (
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// refusalStatus is the HTTP status of every code that an operation refuses with.
var refusalStatus = map[cloudapi.Code]int{
	cloudapi.CodeInvalidField:        http.StatusBadRequest,
	cloudapi.CodeTargetUnavailable:   http.StatusBadRequest,
	cloudapi.CodeNSGoOutdated:        http.StatusBadRequest,
	cloudapi.CodeRefNotFound:         http.StatusBadRequest,
	cloudapi.CodePlanRequired:        http.StatusPaymentRequired,
	cloudapi.CodeApplePlanRequired:   http.StatusPaymentRequired,
	cloudapi.CodePrivatePlanRequired: http.StatusPaymentRequired,
	cloudapi.CodeCreditsExhausted:    http.StatusPaymentRequired,
	cloudapi.CodeBuildsExhausted:     http.StatusPaymentRequired,
	cloudapi.CodePackagesExhausted:   http.StatusPaymentRequired,
	cloudapi.CodeAccessRequired:      http.StatusForbidden,
	cloudapi.CodeForbiddenRole:       http.StatusForbidden,
	cloudapi.CodeForbiddenScope:      http.StatusForbidden,
	cloudapi.CodeWorkspaceSuspended:  http.StatusForbidden,
	cloudapi.CodeFreeBuildsPaused:    http.StatusForbidden,
	cloudapi.CodeAccountTooNew:       http.StatusForbidden,
	cloudapi.CodeNotFound:            http.StatusNotFound,
	cloudapi.CodeAlreadyEnded:        http.StatusConflict,
	cloudapi.CodeRefAmbiguous:        http.StatusConflict,
	cloudapi.CodeSigningRequired:     http.StatusConflict,
	cloudapi.CodeIdempotencyConflict: http.StatusConflict,
	cloudapi.CodeApprovalMismatch:    http.StatusConflict,
	cloudapi.CodeAlreadyExists:       http.StatusConflict,
	cloudapi.CodeLimitReached:        http.StatusConflict,
	cloudapi.CodeLastOwner:           http.StatusConflict,
	cloudapi.CodePersonalWorkspace:   http.StatusConflict,
	cloudapi.CodeRateLimited:         http.StatusTooManyRequests,
	cloudapi.CodeSubscriptionActive:  http.StatusConflict,
	cloudapi.CodeAccountInUse:        http.StatusConflict,
	cloudapi.CodeTermsRequired:       http.StatusForbidden,
	cloudapi.CodeGitHubUnconfirmed:   http.StatusBadGateway,
	cloudapi.CodeUnauthenticated:     http.StatusUnauthorized,
	cloudapi.CodeClientOutdated:      http.StatusUpgradeRequired,
	cloudapi.CodeInternal:            http.StatusInternalServerError,
	cloudapi.CodeMailUnsent:          http.StatusBadGateway,
}

// refuse says why the server does not do what was asked. Clients branch on the code, and pages show the message.
func refuse(code cloudapi.Code, message string) *cloudapi.Error {
	return refuseField(code, "", message)
}

// refuseField is refuse for one part of the request, named as in the API.
func refuseField(code cloudapi.Code, field, message string) *cloudapi.Error {
	return &cloudapi.Error{Code: code, Field: field, Message: message, Status: refusalStatus[code]}
}

// fieldRepository is what the API calls the repository of a request.
const fieldRepository = "repository_id"

func requireRole(role, min store.Role) error {
	if !role.AtLeast(min) {
		return refuse(cloudapi.CodeForbiddenRole, "Your role in this workspace does not allow that.")
	}
	return nil
}

// requireTeam checks the role for what personal workspaces do not have.
func requireTeam(workspace store.Membership, min store.Role) error {
	if err := requireRole(workspace.Role, min); err != nil {
		return err
	}
	if workspace.Personal() {
		return refuse(cloudapi.CodePersonalWorkspace, "A personal workspace is for one person. Convert it to a team, or create a team workspace.")
	}
	return nil
}

// unconfirmed refuses because of an answer of GitHub, or none. The cause stays in the error, because a page answers an ended authorization with a new sign-in.
func unconfirmed(message string, cause error) error {
	slog.Warn("github request failed", "error", cause)
	return fmt.Errorf("%w: %w", refuse(cloudapi.CodeGitHubUnconfirmed, message), cause)
}

// needsSignIn reports whether only the user can renew the authorization on GitHub, at /auth/start.
func needsSignIn(err error) bool {
	return errors.Is(err, errReauthorize) || errors.Is(err, githubclient.ErrUnauthorized)
}

// buildFailure answers a page request for an error of an operation. A refusal says why itself, and message stands for any other error.
func (s *Server) buildFailure(w http.ResponseWriter, r *http.Request, message string, err error) {
	var refused *cloudapi.Error
	switch {
	case needsSignIn(err):
		http.Redirect(w, r, "/auth/start", http.StatusSeeOther)
	case errors.As(err, &refused):
		s.fail(w, r, refused.Status, refused.Message)
	default:
		slog.ErrorContext(r.Context(), "build page failed", "path", r.URL.Path, "error", err)
		s.fail(w, r, http.StatusInternalServerError, message)
	}
}

// pageLink leads to the page where a person can remove the reason of a refusal. Without a URL, the label says who can.
type pageLink struct{ URL, Label string }

func (s *Server) fixFor(refused *cloudapi.Error, role store.Role) pageLink {
	switch refused.Code {
	case cloudapi.CodeWorkspaceSuspended:
		return s.support().contact("Contact support", "Stopped builds")
	case cloudapi.CodeTermsRequired:
		return pageLink{URL: "/terms", Label: "Read and accept the terms"}
	case cloudapi.CodeSubscriptionActive:
		return pageLink{URL: "/billing", Label: "Open billing"}
	case cloudapi.CodePlanRequired, cloudapi.CodeApplePlanRequired, cloudapi.CodePrivatePlanRequired,
		cloudapi.CodeCreditsExhausted, cloudapi.CodeBuildsExhausted, cloudapi.CodePackagesExhausted, cloudapi.CodeFreeBuildsPaused, cloudapi.CodeAccountTooNew:
		if role.AtLeast(store.RoleAdmin) {
			return pageLink{URL: "/billing", Label: "Open billing"}
		}
		return pageLink{Label: "An admin of this workspace can change the plan."}
	case cloudapi.CodeSigningRequired:
		if role.AtLeast(store.RoleAdmin) {
			return pageLink{URL: "/signing", Label: "Open signing"}
		}
		return pageLink{Label: "An admin of this workspace can change signing."}
	case cloudapi.CodeNotFound:
		if refused.Field == fieldRepository {
			return pageLink{URL: "/repositories", Label: "Open repositories"}
		}
	}
	return pageLink{}
}

// formState is a refused form that its page shows again with what the person typed.
type formState struct {
	// Section is the id of the card with the form, and ID tells the forms of a card apart.
	Section string
	ID      string
	Refused *cloudapi.Error
	Fix     pageLink
	values  url.Values
}

// Value returns what the person typed into a form, or the fallback in a form that was not refused.
func (f formState) Value(id, field, fallback string) string {
	if f.Refused == nil || f.ID != id {
		return fallback
	}
	return f.values.Get(field)
}

// Has reports whether the person chose a value of a field that takes several.
func (f formState) Has(id, field, value string) bool {
	return f.Refused != nil && f.ID == id && slices.Contains(f.values[field], value)
}

// At returns the refusal of a field, to show under it, or nil. The fields have the names of the API, such as repository_id.
func (f formState) At(id, field string) *formState {
	if f.Refused == nil || f.ID != id || f.Refused.Field != field {
		return nil
	}
	return &f
}

// Above returns the refusal of a form, to show above it, or nil. The fields are those that show a refusal themselves with At.
func (f formState) Above(id string, fields ...string) *formState {
	if f.Refused == nil || f.ID != id || slices.Contains(fields, f.Refused.Field) {
		return nil
	}
	return &f
}

// Invalid marks the control of a refused field for screen readers. The partial field-error has the id.
func (f formState) Invalid(id, field string) template.HTMLAttr {
	if f.At(id, field) == nil {
		return ""
	}
	return `aria-invalid="true" aria-describedby="refused"`
}

// status is what the page with the form answers.
func (f formState) status() int {
	if f.Refused == nil {
		return http.StatusOK
	}
	return f.Refused.Status
}

// refusedForm returns the form of a request to show again. It is false for errors that the form cannot show: those that are no refusal, those that need a new sign-in, and those for people or workspaces whose page has no such form.
func (s *Server) refusedForm(r *http.Request, section, id string, role store.Role, err error) (formState, bool) {
	var refused *cloudapi.Error
	if needsSignIn(err) || !errors.As(err, &refused) || refused.Code == cloudapi.CodeForbiddenRole || refused.Code == cloudapi.CodePersonalWorkspace {
		return formState{}, false
	}
	return formState{Section: section, ID: id, Refused: refused, Fix: s.fixFor(refused, role), values: r.PostForm}, true
}
