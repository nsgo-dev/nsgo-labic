package gcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// The classes of a failure, for errors.Is. A failure of no class is a fault of the network or of Google Cloud, and the same request may work later.
var (
	// ErrCapacity says that the zone or the subnet has no room for the machine now.
	ErrCapacity = errors.New("out of capacity")
	// ErrQuota says that a quota or a request rate of the project is used up.
	ErrQuota = errors.New("quota exceeded")
	// ErrConfiguration says that Google Cloud refuses the request until an operator changes the settings, the permissions or the project.
	ErrConfiguration = errors.New("configuration refused")
)

// classify returns the class of a failure, or nil. The codes decide first, because Compute Engine reports a used up quota as 403.
func classify(status int, codes []string) error {
	for _, code := range codes {
		// Requests answer in camel case and operations in upper case with underscores.
		code = strings.ToUpper(strings.ReplaceAll(code, "_", ""))
		switch {
		case strings.Contains(code, "RESOURCEPOOLEXHAUSTED"), strings.Contains(code, "IPSPACEEXHAUSTED"):
			return ErrCapacity
		case strings.Contains(code, "QUOTA"), strings.Contains(code, "RATELIMITEXCEEDED"), strings.Contains(code, "RATEEXCEEDED"):
			return ErrQuota
		}
	}
	switch status {
	case http.StatusTooManyRequests:
		return ErrQuota
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusPreconditionFailed:
		return ErrConfiguration
	}
	return nil
}

func failure(action, message string, status int, codes []string) error {
	if class := classify(status, codes); class != nil {
		return fmt.Errorf("gcp %s: %w: %s", action, class, message)
	}
	return fmt.Errorf("gcp %s: %s", action, message)
}

// answerFailure describes an answer that is not a success.
func answerFailure(action string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var answer struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	message := resp.Status
	var codes []string
	if json.Unmarshal(body, &answer) == nil {
		if answer.Error.Message != "" {
			message += ": " + answer.Error.Message
		}
		for _, item := range answer.Error.Errors {
			codes = append(codes, item.Reason)
		}
	}
	return failure(action, message, resp.StatusCode, codes)
}
