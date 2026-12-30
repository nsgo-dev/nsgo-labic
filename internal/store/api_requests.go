package store

import (
	"context"
	"time"
)

const (
	// APIRequestTTL is how long an idempotency key keeps its request.
	APIRequestTTL = 24 * time.Hour
	// apiRequestRun is how long a request with a key may run. After it, the server that ran it is gone, and the key is free again.
	apiRequestRun = time.Minute
)

// APIRequest is a change that came with an idempotency key.
type APIRequest struct {
	ID     int64
	UserID int64
	Key    string
	// Hash is what the key came with.
	Hash string
	// BuildID is zero while the request runs.
	BuildID   int64
	CreatedAt time.Time
}

// free reports whether the key may be used for another request.
func (r APIRequest) free(now time.Time) bool {
	return !r.CreatedAt.After(now.Add(-APIRequestTTL)) || r.BuildID == 0 && !r.CreatedAt.After(now.Add(-apiRequestRun))
}

// APIRequestStore keeps the idempotency keys of the API. CreateBuild ends a request in the transaction that adds its build.
type APIRequestStore interface {
	// HoldAPIRequest keeps the key for a new request and returns it with its id and true. When the key is taken, it returns the request that has it, and false.
	HoldAPIRequest(ctx context.Context, request APIRequest) (APIRequest, bool, error)
	// ReleaseAPIRequest frees the key of a request that started no build.
	ReleaseAPIRequest(ctx context.Context, id int64) error
	// PruneAPIRequests deletes the keys that are free by age.
	PruneAPIRequests(ctx context.Context, now time.Time) error
}
