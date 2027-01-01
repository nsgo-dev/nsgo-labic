package cloudapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

func get[T any](ctx context.Context, c *Client, query url.Values, segments ...string) (T, error) {
	return send[T](ctx, c, call{method: http.MethodGet, path: path(segments...), query: query})
}

func post[T any](ctx context.Context, c *Client, body any, segments ...string) (T, error) {
	return send[T](ctx, c, call{method: http.MethodPost, path: path(segments...), body: body})
}

func remove(ctx context.Context, c *Client, segments ...string) error {
	_, err := send[struct{}](ctx, c, call{method: http.MethodDelete, path: path(segments...)})
	return err
}

// Meta returns what the server offers.
func (c *Client) Meta(ctx context.Context) (Meta, error) { return get[Meta](ctx, c, nil, "meta") }

// ExchangeCode turns an authorization code into a token.
func (c *Client) ExchangeCode(ctx context.Context, r TokenRequest) (Token, error) {
	return post[Token](ctx, c, r, "auth", "token")
}

// Pair turns a pairing code into a token.
func (c *Client) Pair(ctx context.Context, r PairRequest) (Token, error) {
	return post[Token](ctx, c, r, "auth", "pair")
}

// Me returns the signed-in user with the workspaces.
func (c *Client) Me(ctx context.Context) (Me, error) { return get[Me](ctx, c, nil, "me") }

// DeleteMe deletes the account. It is refused with status 409 while workspaces need a new owner, and Error.Details lists them.
func (c *Client) DeleteMe(ctx context.Context) error { return remove(ctx, c, "me") }

// Tokens returns the user's signed-in devices and tools.
func (c *Client) Tokens(ctx context.Context) (Page[TokenInfo], error) {
	return get[Page[TokenInfo]](ctx, c, nil, "me", "tokens")
}

// CurrentToken names the token of the request in RevokeToken, so signing out needs no list first. Any token may end itself, whatever its scopes.
const CurrentToken = "current"

// RevokeToken ends a token at once.
func (c *Client) RevokeToken(ctx context.Context, id string) error {
	return remove(ctx, c, "me", "tokens", id)
}

// PutDevice registers where push messages go. The client chooses the id and keeps it.
func (c *Client) PutDevice(ctx context.Context, id string, d Device) error {
	_, err := send[struct{}](ctx, c, call{method: http.MethodPut, path: path("me", "devices", id), body: d})
	return err
}

func (c *Client) DeleteDevice(ctx context.Context, id string) error {
	return remove(ctx, c, "me", "devices", id)
}

// AcceptInvitation joins the workspace and returns the membership.
func (c *Client) AcceptInvitation(ctx context.Context, id string) (WorkspaceRef, error) {
	return post[WorkspaceRef](ctx, c, nil, "invitations", id, "accept")
}

func (c *Client) DeclineInvitation(ctx context.Context, id string) error {
	_, err := post[struct{}](ctx, c, nil, "invitations", id, "decline")
	return err
}

func (c *Client) Workspace(ctx context.Context, id string) (Workspace, error) {
	return get[Workspace](ctx, c, nil, "workspaces", id)
}

func (c *Client) Repositories(ctx context.Context, workspace string) (Page[Repository], error) {
	return get[Page[Repository]](ctx, c, nil, "workspaces", workspace, "repositories")
}

func (c *Client) Targets(ctx context.Context, workspace string) (Page[Target], error) {
	return get[Page[Target]](ctx, c, nil, "workspaces", workspace, "targets")
}

// BuildFilter chooses builds of a workspace. Zero fields choose all.
type BuildFilter struct {
	Releases bool
	// Status matches any of them.
	Status       []BuildStatus
	RepositoryID string
	Target       string
	// Mine leaves the builds that the user started.
	Mine bool
	// Before is the Next of the page before.
	Before string
	// Limit is 30 when zero, and at most 100.
	Limit int
}

func (c *Client) Builds(ctx context.Context, workspace string, f BuildFilter) (Page[Build], error) {
	q := url.Values{}
	for _, status := range f.Status {
		q.Add("status", string(status))
	}
	if f.RepositoryID != "" {
		q.Set("repository", f.RepositoryID)
	}
	if f.Target != "" {
		q.Set("target", f.Target)
	}
	if f.Releases {
		q.Set("releases", "true")
	}
	if f.Mine {
		q.Set("mine", "true")
	}
	if f.Before != "" {
		q.Set("before", f.Before)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	return get[Page[Build]](ctx, c, q, "workspaces", workspace, "builds")
}

func (c *Client) StartBuild(ctx context.Context, workspace string, b StartBuild, key string) (BuildDetail, error) {
	return send[BuildDetail](ctx, c, call{method: http.MethodPost, path: path("workspaces", workspace, "builds"), body: b, key: key})
}

// StartBuilds starts a build for each target, or none. It needs a server with FeatureBatch.
func (c *Client) StartBuilds(ctx context.Context, workspace string, b StartBuilds, key string) ([]Build, error) {
	started, err := send[Page[Build]](ctx, c, call{method: http.MethodPost, path: path("workspaces", workspace, "builds", "batch"), body: b, key: key})
	return started.Items, err
}

func (c *Client) Build(ctx context.Context, id string) (BuildDetail, error) {
	return get[BuildDetail](ctx, c, nil, "builds", id)
}

func (c *Client) CancelBuild(ctx context.Context, id string) (BuildDetail, error) {
	return post[BuildDetail](ctx, c, nil, "builds", id, "cancel")
}

func (c *Client) RetryBuild(ctx context.Context, id string, r RetryBuild, key string) (BuildDetail, error) {
	return send[BuildDetail](ctx, c, call{method: http.MethodPost, path: path("builds", id, "retry"), body: r, key: key})
}

func (c *Client) ApproveBuild(ctx context.Context, id string, a Approval, key string) (BuildDetail, error) {
	return send[BuildDetail](ctx, c, call{method: http.MethodPost, path: path("builds", id, "approve"), body: a, key: key})
}

func (c *Client) RejectBuild(ctx context.Context, id string, a Approval, key string) (BuildDetail, error) {
	return send[BuildDetail](ctx, c, call{method: http.MethodPost, path: path("builds", id, "reject"), body: a, key: key})
}

// PackageLink returns a short-lived address of a package. Ask for it right before using it.
func (c *Client) PackageLink(ctx context.Context, build, pkg string, purpose LinkPurpose) (PackageLink, error) {
	return post[PackageLink](ctx, c, struct {
		Purpose LinkPurpose `json:"purpose"`
	}{purpose}, "builds", build, "packages", pkg, "link")
}

func (c *Client) Members(ctx context.Context, workspace string) (Page[Member], error) {
	return get[Page[Member]](ctx, c, nil, "workspaces", workspace, "members")
}

func (c *Client) SetMemberRole(ctx context.Context, workspace, member string, role Role) (Member, error) {
	return send[Member](ctx, c, call{method: http.MethodPatch, path: path("workspaces", workspace, "members", member), body: struct {
		Role Role `json:"role"`
	}{role}})
}

func (c *Client) RemoveMember(ctx context.Context, workspace, member string) error {
	return remove(ctx, c, "workspaces", workspace, "members", member)
}

func (c *Client) Invite(ctx context.Context, workspace string, i Invite) (Invitation, error) {
	return post[Invitation](ctx, c, i, "workspaces", workspace, "invitations")
}

func (c *Client) Hosts(ctx context.Context, workspace string) (Page[Host], error) {
	return get[Page[Host]](ctx, c, nil, "workspaces", workspace, "hosts")
}

// Audit returns events before a cursor, or the newest ones for an empty one.
func (c *Client) Audit(ctx context.Context, workspace, before string) (Page[Event], error) {
	q := url.Values{}
	if before != "" {
		q.Set("before", before)
	}
	return get[Page[Event]](ctx, c, q, "workspaces", workspace, "audit")
}

func (c *Client) SetSigning(ctx context.Context, workspace string, s Signing) (Signing, error) {
	return send[Signing](ctx, c, call{method: http.MethodPatch, path: path("workspaces", workspace, "signing"), body: s})
}

func (c *Client) OperatorHealth(ctx context.Context) (OperatorHealth, error) {
	return get[OperatorHealth](ctx, c, nil, "operator", "health")
}

func (c *Client) OperatorQueue(ctx context.Context) (OperatorQueue, error) {
	return get[OperatorQueue](ctx, c, nil, "operator", "queue")
}

func (c *Client) OperatorHosts(ctx context.Context) (Page[Host], error) {
	return get[Page[Host]](ctx, c, nil, "operator", "hosts")
}

func (c *Client) OperatorActivity(ctx context.Context) (OperatorActivity, error) {
	return get[OperatorActivity](ctx, c, nil, "operator", "activity")
}

type reasonBody struct {
	Reason string `json:"reason"`
}

// SuspendWorkspace stops the builds of a workspace.
func (c *Client) SuspendWorkspace(ctx context.Context, workspace, reason string) error {
	_, err := post[struct{}](ctx, c, reasonBody{reason}, "operator", "workspaces", workspace, "suspend")
	return err
}

func (c *Client) ResumeWorkspace(ctx context.Context, workspace, reason string) error {
	_, err := post[struct{}](ctx, c, reasonBody{reason}, "operator", "workspaces", workspace, "resume")
	return err
}

func (c *Client) SetLaunches(ctx context.Context, l Launches) error {
	_, err := send[struct{}](ctx, c, call{method: http.MethodPut, path: path("operator", "launches"), body: l})
	return err
}
