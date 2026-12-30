package cloudapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Code names a refusal. Clients branch on it and show their own words.
type Code string

const (
	CodeUnauthenticated     Code = "unauthenticated"
	CodeAccessRequired      Code = "access_required"
	CodeForbiddenRole       Code = "forbidden_role"
	CodeForbiddenScope      Code = "forbidden_scope"
	CodeNotFound            Code = "not_found"
	CodeInvalidField        Code = "invalid_field"
	CodeWorkspaceSuspended  Code = "workspace_suspended"
	CodePlanRequired        Code = "plan_required"
	CodeApplePlanRequired   Code = "apple_plan_required"
	CodePrivatePlanRequired Code = "private_plan_required"
	CodeCreditsExhausted    Code = "credits_exhausted"
	CodeBuildsExhausted     Code = "builds_exhausted"
	CodePackagesExhausted   Code = "packages_exhausted"
	CodeFreeBuildsPaused    Code = "free_builds_paused"
	CodeAccountTooNew       Code = "account_too_new"
	CodeTargetUnavailable   Code = "target_unavailable"
	CodeNSGoOutdated        Code = "nsgo_outdated"
	CodeRefNotFound         Code = "ref_not_found"
	CodeRefAmbiguous        Code = "ref_ambiguous"
	CodeSigningRequired     Code = "signing_required"
	CodeGitHubUnconfirmed   Code = "github_unconfirmed"
	CodeAlreadyEnded        Code = "already_ended"
	CodeApprovalMismatch    Code = "approval_mismatch"
	CodeIdempotencyConflict Code = "idempotency_conflict"
	CodeAlreadyExists       Code = "already_exists"
	CodeLimitReached        Code = "limit_reached"
	CodeLastOwner           Code = "last_owner"
	CodePersonalWorkspace   Code = "personal_workspace"
	CodeMailUnsent          Code = "mail_unsent"
	CodeSubscriptionActive  Code = "subscription_active"
	CodeAccountInUse        Code = "account_in_use"
	CodeTermsRequired       Code = "terms_required"
	CodeRateLimited         Code = "rate_limited"
	CodeClientOutdated      Code = "client_outdated"
	CodeInternal            Code = "internal"
)

// Error is an answer that refuses a request. The server sends it as {"error": {...}}.
type Error struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
	// Field names the part of the request that CodeInvalidField refuses.
	Field     string          `json:"field,omitempty"`
	Details   json.RawMessage `json:"details,omitempty"`
	RequestID string          `json:"request_id"`

	// Status is the HTTP status. A client fills it in, and RetryAfter from the header of that name.
	Status     int           `json:"-"`
	RetryAfter time.Duration `json:"-"`
}

// ErrorBody is the JSON around an Error.
type ErrorBody struct {
	Error *Error `json:"error"`
}

func (e *Error) Error() string {
	code := e.Code
	if code == "" {
		// Something between the client and the server answered.
		return fmt.Sprintf("cloudapi: unexpected answer: %d %s", e.Status, http.StatusText(e.Status))
	}
	if e.Message == "" {
		return "cloudapi: " + string(code)
	}
	return "cloudapi: " + string(code) + ": " + e.Message
}

// CodeOf returns the code of a refusal, or "" for any other error.
func CodeOf(err error) Code {
	var refused *Error
	if errors.As(err, &refused) {
		return refused.Code
	}
	return ""
}

// Unreachable reports whether err means that no NSGo Cloud server answered, such as a lost connection or the sign-in page of a public network.
func Unreachable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var refused *Error
	return !errors.As(err, &refused) || refused.Code == ""
}

// KeySettled reports whether a call with an idempotency key came to an end, so that the next change needs a new key. While the outcome is unknown, or something refused the request before the API looked at its key, such as a rate limit, the next attempt must send the same one.
func KeySettled(err error) bool {
	return !Unknown(err) && !Unreachable(err) && CodeOf(err) != CodeRateLimited
}

// Unknown reports whether a change may have been made although the call failed. Repeat it with the same idempotency key to find out.
func Unknown(err error) bool {
	if err == nil {
		return false
	}
	var refused *Error
	return !errors.As(err, &refused) || refused.Status >= http.StatusInternalServerError
}
