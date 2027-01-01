package server

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// refusalCase is a member with a workspace who asks for something that the server refuses.
type refusalCase struct {
	*buildHarness
	ctx  context.Context
	user store.User
	in   store.Membership
}

func (c *refusalCase) must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// team moves the case to a team workspace of the user.
func (c *refusalCase) team(t *testing.T, plan string) {
	t.Helper()
	created, err := c.app.createWorkspace(c.ctx, c.user, "Acme")
	c.must(t, err)
	if plan != "" {
		c.must(t, c.store.SetWorkspacePlan(c.ctx, idOf(created.ID), plan))
	}
	c.in, err = c.store.WorkspaceMember(c.ctx, idOf(created.ID), c.user.ID)
	c.must(t, err)
}

// request asks for a build, with one part changed.
func (c *refusalCase) request(change func(*cloudapi.StartBuild)) error {
	in := cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "linux_x64"}
	if change != nil {
		change(&in)
	}
	_, err := c.app.createBuilds(c.ctx, c.user, c.in, cloudapi.StartBuilds{
		RepositoryID: in.RepositoryID, Ref: in.Ref, Targets: []string{in.Target}, Channel: in.Channel, AppDir: in.AppDir, Pool: in.Pool, Signing: in.Signing,
	})
	return err
}

// used fills the plan with builds that a member started before.
func (c *refusalCase) used(t *testing.T, builds int, creditsPerMinute int64) store.Build {
	t.Helper()
	var last store.Build
	for range builds {
		var err error
		last, err = c.store.CreateBuild(c.ctx, store.Build{
			WorkspaceID: c.in.ID, UserID: c.user.ID, RepositoryGitHubID: 101, Repository: "acme/one", Ref: "main", Target: "linux_x64",
			HostOS: store.OSLinux, Pool: store.PoolPlatform, CreditsPerMinute: creditsPerMinute,
		}, store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 1}, buildPeriodStart(c.app.now()), c.app.now())
		c.must(t, err)
	}
	return last
}

func (c *refusalCase) source(repositoryID, sourceID string) error {
	return c.app.allowSource(c.ctx, c.user, c.in, repositoryID, sourceID)
}

func (c *refusalCase) invited(login string) error {
	_, err := c.app.invite(c.ctx, c.user, c.in, cloudapi.Invite{Login: login, Role: cloudapi.RoleViewer})
	return err
}

// TestEveryRefusalHasACode fails when an operation refuses without a code or a status, and when a code has no case here.
func TestEveryRefusalHasACode(t *testing.T) {
	linux := signing.Scope{Systems: []string{"linux"}}
	env := store.BuildSecret{Kind: "env", Name: "NSGO_X", Scope: linux}
	cases := []struct {
		name, plan string
		code       cloudapi.Code
		field      string
		do         func(t *testing.T, c *refusalCase) error
	}{
		{"viewer builds", "starter", cloudapi.CodeForbiddenRole, "", func(_ *testing.T, c *refusalCase) error { c.in.Role = store.RoleViewer; return c.request(nil) }},
		{"no repository", "starter", cloudapi.CodeInvalidField, "repository_id", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.RepositoryID = "" })
		}},
		{"unknown target", "starter", cloudapi.CodeTargetUnavailable, "target", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Target = "amiga" })
		}},
		{"no store package", "starter", cloudapi.CodeInvalidField, "channel", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Target, in.Channel = "web", "store" })
		}},
		{"unknown signing", "starter", cloudapi.CodeInvalidField, "signing", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Signing = "perhaps" })
		}},
		{"nothing to sign with", "starter", cloudapi.CodeSigningRequired, "signing", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Target, in.Channel = "android_arm64", "store" })
		}},
		{"unknown pool", "starter", cloudapi.CodeInvalidField, "pool", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Pool = "moon" })
		}},
		{"folder outside", "starter", cloudapi.CodeInvalidField, "app_dir", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.AppDir = "../x" })
		}},
		{"flag as ref", "starter", cloudapi.CodeInvalidField, "ref", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Ref = "--upload-pack" })
		}},
		{"another repository", "starter", cloudapi.CodeNotFound, "repository_id", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.RepositoryID = "999" })
		}},
		{"GitHub is down", "starter", cloudapi.CodeGitHubUnconfirmed, "", func(_ *testing.T, c *refusalCase) error {
			c.github.repoErrs = map[int64]error{10: errors.New("outage")}
			return c.request(nil)
		}},
		{"suspended", "starter", cloudapi.CodeWorkspaceSuspended, "", func(_ *testing.T, c *refusalCase) error { c.in.Suspended = "Unusual activity."; return c.request(nil) }},
		{"team without a plan", "", cloudapi.CodePlanRequired, "", func(t *testing.T, c *refusalCase) error { c.team(t, ""); return c.request(nil) }},
		{"new account", "", cloudapi.CodeAccountTooNew, "", func(_ *testing.T, c *refusalCase) error {
			c.app.cfg.Builds.FreeAccountDays = 30
			return c.request(nil)
		}},
		{"Apple on the free plan", "", cloudapi.CodeApplePlanRequired, "target", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Target = "ios" })
		}},
		{"Apple during the waiting list", "", cloudapi.CodeTargetUnavailable, "target", func(_ *testing.T, c *refusalCase) error {
			c.app.cfg.Builds.Apple = config.AppleWaitlist
			return c.request(func(in *cloudapi.StartBuild) { in.Target = "ios" })
		}},
		{"closed deployment", "", cloudapi.CodeAccessRequired, "", func(_ *testing.T, c *refusalCase) error {
			c.app.cfg.Edition = config.Official
			return c.app.admit(c.ctx, githubclient.User{ID: 66, Login: "mallory"})
		}},
		{"no Mac", "starter", cloudapi.CodeTargetUnavailable, "target", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Target = "ios" })
		}},
		{"private on the free plan", "", cloudapi.CodePrivatePlanRequired, "repository_id", func(_ *testing.T, c *refusalCase) error { return c.request(nil) }},
		{"missing ref", "starter", cloudapi.CodeRefNotFound, "ref", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Ref = "missing" })
		}},
		{"ambiguous ref", "starter", cloudapi.CodeRefAmbiguous, "ref", func(_ *testing.T, c *refusalCase) error {
			return c.request(func(in *cloudapi.StartBuild) { in.Ref = "both" })
		}},
		{"wrong app directory", "starter", cloudapi.CodeInvalidField, "app_dir", func(_ *testing.T, c *refusalCase) error {
			c.github.files = map[int64][]string{101: {"app/nsgo.yaml"}}
			return c.request(nil)
		}},
		{"an old NSGo", "starter", cloudapi.CodeNSGoOutdated, "app_dir", func(_ *testing.T, c *refusalCase) error {
			c.github.contents = map[string]string{"go.mod": "module example.com/app\n\nrequire github.com/nsgo-dev/nsgo v0.5.3\n"}
			return c.request(func(in *cloudapi.StartBuild) { in.AppDir = "apps/notes" })
		}},
		{"private sources on the free plan", "", cloudapi.CodePrivatePlanRequired, "", func(_ *testing.T, c *refusalCase) error { return c.source("101", "102") }},
		{"a repository as its own source", "starter", cloudapi.CodeInvalidField, "source_repository_id", func(_ *testing.T, c *refusalCase) error { return c.source("101", "101") }},
		{"another source", "starter", cloudapi.CodeNotFound, "source_repository_id", func(_ *testing.T, c *refusalCase) error { return c.source("101", "999") }},
		{"a source for another repository", "starter", cloudapi.CodeNotFound, "repository_id", func(_ *testing.T, c *refusalCase) error { return c.source("999", "102") }},
		{"a source of another account", "starter", cloudapi.CodeInvalidField, "source_repository_id", func(t *testing.T, c *refusalCase) error {
			c.canRead(t, "alice", 20, githubclient.Repo{ID: 201, FullName: "other/lib", Private: true})
			return c.source("101", "201")
		}},
		{"many sources", "starter", cloudapi.CodeLimitReached, "", func(t *testing.T, c *refusalCase) error {
			c.must(t, c.source("101", "102"))
			for i := range maxSources - 1 {
				c.must(t, c.store.AllowSourceRepository(c.ctx, store.SourceRepository{WorkspaceID: c.in.ID, RepositoryGitHubID: 101, GitHubID: int64(1000 + i), UserID: c.user.ID}, maxSources))
			}
			// One that is there already can be allowed by somebody else.
			c.must(t, c.source("101", "102"))
			c.must(t, c.app.disallowSource(c.ctx, c.user, c.in, "101", "102"))
			c.must(t, c.store.AllowSourceRepository(c.ctx, store.SourceRepository{WorkspaceID: c.in.ID, RepositoryGitHubID: 101, GitHubID: 2000, UserID: c.user.ID}, maxSources))
			return c.source("101", "102")
		}},
		{"a source that was not allowed", "starter", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error {
			return c.app.disallowSource(c.ctx, c.user, c.in, "101", "102")
		}},
		{"no credits left", "starter", cloudapi.CodeCreditsExhausted, "", func(t *testing.T, c *refusalCase) error { c.used(t, 1, 100_000); return c.request(nil) }},
		{"no builds left", "starter", cloudapi.CodeBuildsExhausted, "", func(t *testing.T, c *refusalCase) error { c.used(t, 150, 0); return c.request(nil) }},
		{"no downloads left", "starter", cloudapi.CodePackagesExhausted, "", func(t *testing.T, c *refusalCase) error {
			c.must(t, c.store.AddPackageDownload(c.ctx, c.in.ID, buildPeriodStart(c.app.now()), 1<<50, 0))
			return c.request(nil)
		}},
		{"no budget left", "", cloudapi.CodeFreeBuildsPaused, "", func(_ *testing.T, c *refusalCase) error {
			c.github.repos["alice-token"][10][0].Private = false
			c.app.cfg.Builds.MachineHourUSD, c.app.cfg.Builds.DailyBudgetUSD = 1, 0.01
			return c.request(nil)
		}},
		{"another build", "starter", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error {
			_, err := c.app.retryBuild(c.ctx, c.user, "999", cloudapi.RetryBuild{})
			return err
		}},
		{"cancelled twice", "starter", cloudapi.CodeAlreadyEnded, "", func(t *testing.T, c *refusalCase) error {
			id := apiID(c.used(t, 1, 1).ID)
			_, err := c.app.cancelBuild(c.ctx, c.user, id)
			c.must(t, err)
			_, err = c.app.cancelBuild(c.ctx, c.user, id)
			return err
		}},
		{"approval of another commit", "starter", cloudapi.CodeApprovalMismatch, "", func(t *testing.T, c *refusalCase) error {
			_, _, err := c.app.decideBuild(c.ctx, c.user, apiID(c.used(t, 1, 1).ID), cloudapi.Approval{CommitSHA: "other"}, true)
			return err
		}},
		{"a key for another request", "starter", cloudapi.CodeIdempotencyConflict, "", func(t *testing.T, c *refusalCase) error {
			start := func(ref string) error {
				r := httptest.NewRequest(http.MethodPost, "/", nil)
				r.Header.Set(cloudapi.IdempotencyHeader, "key")
				_, err := c.app.startOnce(r, apiCaller{user: c.user}, ref, func(ctx context.Context, request int64) ([]store.Build, error) {
					return c.app.startMemberBuilds(ctx, c.user, c.in, 101, []store.Build{{Ref: ref, Target: "linux_x64", Pool: store.PoolPlatform, AppDir: ".", APIRequestID: request}})
				}, c.app.startedBuild)
				return err
			}
			c.must(t, start("main"))
			return start("next")
		}},
		{"another package", "starter", cloudapi.CodeNotFound, "", func(t *testing.T, c *refusalCase) error {
			_, err := c.app.buildPackage(c.ctx, c.used(t, 1, 1), "1")
			return err
		}},
		{"long page", "starter", cloudapi.CodeInvalidField, "limit", func(_ *testing.T, c *refusalCase) error {
			_, err := c.app.listBuilds(c.ctx, c.user, c.in, cloudapi.BuildFilter{Limit: 101})
			return err
		}},
		{"broken cursor", "starter", cloudapi.CodeInvalidField, "before", func(_ *testing.T, c *refusalCase) error {
			_, err := c.app.listBuilds(c.ctx, c.user, c.in, cloudapi.BuildFilter{Before: "x"})
			return err
		}},
		{"broken repository filter", "starter", cloudapi.CodeInvalidField, "repository", func(_ *testing.T, c *refusalCase) error {
			_, err := c.app.listBuilds(c.ctx, c.user, c.in, cloudapi.BuildFilter{RepositoryID: "x"})
			return err
		}},
		{"broken pattern", "starter", cloudapi.CodeInvalidField, "pattern", func(_ *testing.T, c *refusalCase) error { return c.trigger("[") }},
		{"same trigger", "starter", cloudapi.CodeAlreadyExists, "", func(t *testing.T, c *refusalCase) error { c.must(t, c.trigger("v*")); return c.trigger("v*") }},
		{"many triggers", "starter", cloudapi.CodeLimitReached, "", func(t *testing.T, c *refusalCase) error {
			for i := range maxTriggers {
				c.must(t, c.trigger("v"+strconv.Itoa(i)))
			}
			return c.trigger("v*")
		}},
		{"another trigger", "starter", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error { return c.app.deleteTrigger(c.ctx, c.user, c.in, "9") }},
		{"signing on the free plan", "", cloudapi.CodePlanRequired, "", func(_ *testing.T, c *refusalCase) error {
			return c.app.setBuildSecret(c.ctx, c.user, c.in, "101", env, "x")
		}},
		{"variable name", "starter", cloudapi.CodeInvalidField, "name", func(_ *testing.T, c *refusalCase) error {
			return c.app.setBuildSecret(c.ctx, c.user, c.in, "101", store.BuildSecret{Kind: "env", Name: "LD_PRELOAD"}, "x")
		}},
		{"file path", "starter", cloudapi.CodeInvalidField, "name", func(_ *testing.T, c *refusalCase) error {
			return c.app.setBuildSecret(c.ctx, c.user, c.in, "101", store.BuildSecret{Kind: "file", Name: "/etc/passwd"}, "eA==")
		}},
		{"file contents", "starter", cloudapi.CodeInvalidField, "value", func(_ *testing.T, c *refusalCase) error {
			return c.app.setBuildSecret(c.ctx, c.user, c.in, "101", store.BuildSecret{Kind: "file", Name: "a.pfx", Scope: linux}, "%%%")
		}},
		{"empty value", "starter", cloudapi.CodeInvalidField, "value", func(_ *testing.T, c *refusalCase) error {
			return c.app.setBuildSecret(c.ctx, c.user, c.in, "101", env, "")
		}},
		{"kind of secret", "starter", cloudapi.CodeInvalidField, "kind", func(_ *testing.T, c *refusalCase) error {
			return c.app.setBuildSecret(c.ctx, c.user, c.in, "101", store.BuildSecret{Kind: "poem"}, "x")
		}},
		{"many secrets", "starter", cloudapi.CodeLimitReached, "", func(t *testing.T, c *refusalCase) error {
			for i := range maxSecretsPerRepo {
				c.must(t, c.app.setBuildSecret(c.ctx, c.user, c.in, "101", store.BuildSecret{Kind: "env", Name: "NSGO_" + strconv.Itoa(i), Scope: linux}, "x"))
			}
			return c.app.setBuildSecret(c.ctx, c.user, c.in, "101", env, "x")
		}},
		{"another secret", "starter", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error { return c.app.deleteBuildSecret(c.ctx, c.user, c.in, "9") }},
		{"targets of a secret", "starter", cloudapi.CodeInvalidField, "systems", func(_ *testing.T, c *refusalCase) error {
			return c.app.setBuildSecret(c.ctx, c.user, c.in, "101", store.BuildSecret{Kind: "env", Name: "NSGO_X"}, "x")
		}},
		{"new targets of a secret", "starter", cloudapi.CodeInvalidField, "systems", func(_ *testing.T, c *refusalCase) error {
			return c.app.setSecretScope(c.ctx, c.user, c.in, "9", signing.Scope{Systems: []string{"amiga"}})
		}},
		{"targets of another secret", "starter", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error {
			return c.app.setSecretScope(c.ctx, c.user, c.in, "9", linux)
		}},
		{"no credential file", "starter", cloudapi.CodeInvalidField, "file", func(_ *testing.T, c *refusalCase) error {
			return c.app.setCredential(c.ctx, c.user, c.in, "101", signing.Credential{Kind: signing.AndroidKeystore})
		}},
		{"large credential file", "starter", cloudapi.CodeInvalidField, "file", func(_ *testing.T, c *refusalCase) error {
			return c.app.setCredential(c.ctx, c.user, c.in, "101", signing.Credential{Kind: signing.AndroidKeystore, File: make([]byte, maxSecretBytes+1)})
		}},
		{"broken credential", "starter", cloudapi.CodeInvalidField, "file", func(_ *testing.T, c *refusalCase) error {
			return c.app.setCredential(c.ctx, c.user, c.in, "101", signing.Credential{Kind: signing.AndroidKeystore, File: []byte("x")})
		}},
		{"branches that sign", "starter", cloudapi.CodeInvalidField, "branches", func(_ *testing.T, c *refusalCase) error {
			return c.app.setSigningRules(c.ctx, c.user, c.in, "101", "main [", "")
		}},
		{"tags that sign", "starter", cloudapi.CodeInvalidField, "tags", func(_ *testing.T, c *refusalCase) error {
			return c.app.setSigningRules(c.ctx, c.user, c.in, "101", "main", "v* [")
		}},
		{"many signing rules", "starter", cloudapi.CodeInvalidField, "tags", func(_ *testing.T, c *refusalCase) error {
			return c.app.setSigningRules(c.ctx, c.user, c.in, "101", "main", "a b c d e f g h i j k l m n o p q r s t")
		}},
		{"workspace name", "", cloudapi.CodeInvalidField, "name", func(_ *testing.T, c *refusalCase) error {
			_, err := c.app.createWorkspace(c.ctx, c.user, "<b>")
			return err
		}},
		{"many workspaces", "", cloudapi.CodeLimitReached, "", func(t *testing.T, c *refusalCase) error {
			for range maxOwnedWorkspaces {
				c.team(t, "")
			}
			_, err := c.app.createWorkspace(c.ctx, c.user, "Acme")
			return err
		}},
		{"rename a personal workspace", "", cloudapi.CodePersonalWorkspace, "", func(_ *testing.T, c *refusalCase) error {
			return c.app.renameWorkspace(c.ctx, c.user, c.in, "Acme")
		}},
		{"last owner", "", cloudapi.CodeLastOwner, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "starter")
			return c.app.removeMember(c.ctx, c.user, c.in, apiID(c.user.ID))
		}},
		{"another member", "", cloudapi.CodeNotFound, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "starter")
			_, err := c.app.setMemberRole(c.ctx, c.user, c.in, "999", cloudapi.RoleViewer)
			return err
		}},
		{"an admin changes an owner", "", cloudapi.CodeForbiddenRole, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "starter")
			c.in.Role = store.RoleAdmin
			_, err := c.app.setMemberRole(c.ctx, c.user, c.in, apiID(c.user.ID), cloudapi.RoleViewer)
			return err
		}},
		{"unknown role", "", cloudapi.CodeForbiddenRole, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "starter")
			_, err := c.app.setMemberRole(c.ctx, c.user, c.in, apiID(c.user.ID), "king")
			return err
		}},
		{"no user name", "", cloudapi.CodeInvalidField, "login", func(t *testing.T, c *refusalCase) error { c.team(t, "starter"); return c.invited("bad name") }},
		{"nobody has the name", "", cloudapi.CodeInvalidField, "login", func(t *testing.T, c *refusalCase) error { c.team(t, "starter"); return c.invited("nobody-here") }},
		{"no place for a member", "", cloudapi.CodePlanRequired, "", func(t *testing.T, c *refusalCase) error { c.team(t, ""); return c.invited("bob") }},
		{"already a member", "", cloudapi.CodeAlreadyExists, "", func(t *testing.T, c *refusalCase) error { c.team(t, "starter"); return c.invited("alice") }},
		{"GitHub does not know who asks", "", cloudapi.CodeGitHubUnconfirmed, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "starter")
			c.github.ended = map[string]bool{"alice-token": true}
			return c.invited("bob")
		}},
		{"many invitations", "", cloudapi.CodeLimitReached, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "starter")
			for i := range maxInvitations {
				_, err := c.store.Invite(c.ctx, store.Invitation{WorkspaceID: c.in.ID, GitHubID: int64(1000 + i), Role: store.RoleViewer, ExpiresAt: c.app.now().Add(time.Hour)})
				c.must(t, err)
			}
			return c.invited("bob")
		}},
		{"another invitation", "", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error { return c.app.declineInvitation(c.ctx, c.user, "9") }},
		{"joining a full workspace", "", cloudapi.CodePlanRequired, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "")
			sent, err := c.store.Invite(c.ctx, store.Invitation{WorkspaceID: c.in.ID, GitHubID: 2, Role: store.RoleViewer, ExpiresAt: c.app.now().Add(time.Hour)})
			c.must(t, err)
			bob, err := c.store.UpsertUser(c.ctx, 2, "bob", "", "")
			c.must(t, err)
			_, err = c.app.acceptInvitation(c.ctx, bob, apiID(sent.ID))
			return err
		}},
		{"repository of another workspace", "", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error { return c.app.removeRepository(c.ctx, c.user, c.in, "9") }},
		{"audit log of a developer", "", cloudapi.CodeForbiddenRole, "", func(_ *testing.T, c *refusalCase) error {
			c.in.Role = store.RoleDeveloper
			_, err := c.app.workspaceEvents(c.ctx, c.in, "")
			return err
		}},
		{"own hosts on a small plan", "starter", cloudapi.CodePlanRequired, "", func(_ *testing.T, c *refusalCase) error { return c.host("mac") }},
		{"host without a name", "enterprise", cloudapi.CodeInvalidField, "name", func(_ *testing.T, c *refusalCase) error { return c.host("") }},
		{"many hosts", "enterprise", cloudapi.CodeLimitReached, "", func(t *testing.T, c *refusalCase) error {
			for range maxWorkspaceHosts {
				c.must(t, c.host("mac"))
			}
			return c.host("mac")
		}},
		{"deleting a personal workspace", "", cloudapi.CodePersonalWorkspace, "", func(_ *testing.T, c *refusalCase) error {
			return c.app.deleteWorkspace(c.ctx, c.user, c.in, c.in.Name)
		}},
		{"deleting another name", "", cloudapi.CodeInvalidField, "name", func(t *testing.T, c *refusalCase) error {
			c.team(t, "")
			return c.app.deleteWorkspace(c.ctx, c.user, c.in, "Other")
		}},
		{"deleting a paid workspace", "", cloudapi.CodeSubscriptionActive, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "")
			c.must(t, c.store.SetSubscriptionPlan(c.ctx, c.in.ID, "team", false, nil))
			return c.app.deleteWorkspace(c.ctx, c.user, c.in, c.in.Name)
		}},
		{"deleting a suspended workspace", "", cloudapi.CodeWorkspaceSuspended, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "")
			c.must(t, c.store.SuspendWorkspace(c.ctx, c.in.ID, "Unusual activity."))
			return c.app.deleteWorkspace(c.ctx, c.user, c.in, c.in.Name)
		}},
		{"deleting a workspace twice", "", cloudapi.CodeNotFound, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "")
			c.must(t, c.app.deleteWorkspace(c.ctx, c.user, c.in, c.in.Name))
			return c.app.deleteWorkspace(c.ctx, c.user, c.in, c.in.Name)
		}},
		{"converting a team", "", cloudapi.CodeAlreadyExists, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "team")
			_, err := c.app.convertWorkspace(c.ctx, c.user, c.in, "Acme")
			return err
		}},
		{"converting one team too many", "", cloudapi.CodeLimitReached, "", func(t *testing.T, c *refusalCase) error {
			personal := c.in
			for range maxOwnedWorkspaces {
				c.team(t, "")
			}
			_, err := c.app.convertWorkspace(c.ctx, c.user, personal, "Acme")
			return err
		}},
		{"deleting another account", "", cloudapi.CodeInvalidField, "login", func(_ *testing.T, c *refusalCase) error { return c.app.deleteAccount(c.ctx, c.user, "bob") }},
		{"deleting an only owner", "", cloudapi.CodeLastOwner, "", func(t *testing.T, c *refusalCase) error {
			c.team(t, "")
			err := c.app.deleteAccount(c.ctx, c.user, c.user.Login)
			var refused *cloudapi.Error
			if want := `[{"id":"` + apiID(c.in.ID) + `","name":"Acme"}]`; !errors.As(err, &refused) || string(refused.Details) != want {
				t.Fatalf("refusal = %+v, want the details %s", err, want)
			}
			return err
		}},
		{"deleting a paying account", "", cloudapi.CodeSubscriptionActive, "", func(t *testing.T, c *refusalCase) error {
			c.must(t, c.store.SetSubscriptionPlan(c.ctx, c.in.ID, "starter", false, nil))
			return c.app.deleteAccount(c.ctx, c.user, c.user.Login)
		}},
		{"deleting an account with an agent", "", cloudapi.CodeAccountInUse, "", func(t *testing.T, c *refusalCase) error {
			enrollTestAgent(t, c.harness)
			return c.app.deleteAccount(c.ctx, c.user, c.user.Login)
		}},
		{"no agreement to the terms", "", cloudapi.CodeTermsRequired, "", func(_ *testing.T, c *refusalCase) error {
			c.app.cfg.Builds.TermsVersion = "1"
			return c.app.acceptTerms(c.ctx, c.user, "1", false, store.TermsAtSignIn, 0)
		}},
		{"agreement to other terms", "", cloudapi.CodeTermsRequired, "", func(_ *testing.T, c *refusalCase) error {
			c.app.cfg.Builds.TermsVersion = "2"
			return c.app.acceptTerms(c.ctx, c.user, "1", true, store.TermsAtSignIn, 0)
		}},
		{"another host", "enterprise", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error { return c.app.revokeBuildHost(c.ctx, c.user, c.in, "9") }},
		{"wrong pairing code", "", cloudapi.CodeUnauthenticated, "", func(_ *testing.T, c *refusalCase) error {
			_, err := c.app.pair(c.ctx, cloudapi.PairRequest{Code: "x", Client: cloudapi.ClientApp})
			return err
		}},
		{"token without the scope", "", cloudapi.CodeForbiddenScope, "", func(_ *testing.T, c *refusalCase) error {
			return requireScope(store.APIToken{Scopes: []string{"read"}}, cloudapi.ScopeAccount)
		}},
		{"another sign-in", "", cloudapi.CodeNotFound, "", func(_ *testing.T, c *refusalCase) error { return c.app.endSignIn(c.ctx, c.user, "9") }},
		{"many requests", "", cloudapi.CodeRateLimited, "", func(t *testing.T, c *refusalCase) error {
			limiter := newRateLimiter(1, 1, 1)
			c.must(t, allowed(limiter, "x"))
			return allowed(limiter, "x")
		}},
		{"a fault of the server", "", cloudapi.CodeInternal, "", func(*testing.T, *refusalCase) error {
			refused := apiRefusal(errors.New("database unavailable"))
			return &refused
		}},
		{"many email codes", "", cloudapi.CodeRateLimited, "", func(t *testing.T, c *refusalCase) error {
			c.app.UseMail(&fakeMailer{})
			for range emailCodesAtOnce {
				c.must(t, c.app.setEmail(c.ctx, c.user, "a@example.com", i18n.English))
				c.app.codeWaits.end(c.user.ID)
			}
			return c.app.setEmail(c.ctx, c.user, "a@example.com", i18n.English)
		}},
		{"two email codes in a minute", "", cloudapi.CodeRateLimited, "", func(t *testing.T, c *refusalCase) error {
			c.app.UseMail(&fakeMailer{})
			c.must(t, c.app.setEmail(c.ctx, c.user, "a@example.com", i18n.English))
			return c.app.setEmail(c.ctx, c.user, "a@example.com", i18n.English)
		}},
		{"mail server is down", "", cloudapi.CodeMailUnsent, "", func(_ *testing.T, c *refusalCase) error {
			c.app.UseMail(&fakeMailer{err: errors.New("no connection")})
			return c.app.setEmail(c.ctx, c.user, "a@example.com", i18n.English)
		}},
	}
	// Only the runner API answers with this. Its own tests check it.
	covered := map[cloudapi.Code]bool{cloudapi.CodeClientOutdated: true}
	for _, tc := range cases {
		covered[tc.code] = true
		t.Run(tc.name, func(t *testing.T) {
			c := &refusalCase{buildHarness: newBuildHarness(t, "", tc.plan), ctx: context.Background()}
			c.github.users["bob-token"] = githubclient.User{ID: 2, Login: "bob"}
			c.canRead(t, "alice", 10, libraryRepo)
			var err error
			c.user, err = c.store.UserByLogin(c.ctx, "alice")
			c.must(t, err)
			c.in, err = c.store.WorkspaceMember(c.ctx, c.workspaceID, c.user.ID)
			c.must(t, err)
			err = tc.do(t, c)
			var refused *cloudapi.Error
			if !errors.As(err, &refused) {
				t.Fatalf("not a refusal with a code: %v", err)
			}
			if refused.Code != tc.code || refused.Field != tc.field || refused.Message == "" || refused.Status < 400 || refused.Status != refusalStatus[tc.code] {
				t.Fatalf("refusal = %+v (status %d)", refused, refused.Status)
			}
		})
	}
	for code := range refusalStatus {
		if !covered[code] {
			t.Errorf("no case refuses with %s", code)
		}
	}
	known := refusalNames(t)
	for name := range refusalCodes(t) {
		if !slices.Contains(known, name) {
			t.Errorf("%s has no status in refusalStatus", name)
		}
	}
}

// TestOperationsCheckTheRole asks as a member with the role below the one that the operation needs. The handlers leave that check to the operations.
func TestOperationsCheckTheRole(t *testing.T) {
	c := &refusalCase{buildHarness: newBuildHarness(t, "", "enterprise"), ctx: context.Background()}
	var err error
	c.user, err = c.store.UserByLogin(c.ctx, "alice")
	c.must(t, err)
	c.team(t, "enterprise")
	bob, err := c.store.UpsertUser(c.ctx, 2, "bob", "", "")
	c.must(t, err)
	sent, err := c.store.Invite(c.ctx, store.Invitation{WorkspaceID: c.in.ID, GitHubID: 2, Role: store.RoleViewer, ExpiresAt: c.app.now().Add(time.Hour)})
	c.must(t, err)
	_, err = c.app.acceptInvitation(c.ctx, bob, apiID(sent.ID))
	c.must(t, err)
	build, alice := apiID(c.used(t, 1, 1).ID), apiID(c.user.ID)
	for name, tc := range map[string]struct {
		below store.Role
		do    func(in store.Membership) error
	}{
		"start a build": {store.RoleViewer, func(in store.Membership) error {
			_, err := c.app.createBuilds(c.ctx, bob, in, cloudapi.StartBuilds{})
			return err
		}},
		"cancel a build": {store.RoleViewer, func(store.Membership) error { _, err := c.app.cancelBuild(c.ctx, bob, build); return err }},
		"build again": {store.RoleViewer, func(store.Membership) error {
			_, err := c.app.retryBuild(c.ctx, bob, build, cloudapi.RetryBuild{SameCommit: true})
			return err
		}},
		"add a trigger": {store.RoleViewer, func(in store.Membership) error {
			return c.app.addTriggers(c.ctx, bob, in, cloudapi.StartBuilds{}, store.RefTag, "v*")
		}},
		"delete a trigger": {store.RoleViewer, func(in store.Membership) error { return c.app.deleteTrigger(c.ctx, bob, in, "9") }},
		"save a secret": {store.RoleDeveloper, func(in store.Membership) error {
			return c.app.setBuildSecret(c.ctx, bob, in, "101", store.BuildSecret{Kind: "env", Name: "NSGO_X"}, "x")
		}},
		"save a credential": {store.RoleDeveloper, func(in store.Membership) error {
			return c.app.setCredential(c.ctx, bob, in, "101", signing.Credential{})
		}},
		"set signing refs":    {store.RoleDeveloper, func(in store.Membership) error { return c.app.setSigningRules(c.ctx, bob, in, "101", "main", "") }},
		"narrow a secret":     {store.RoleDeveloper, func(in store.Membership) error { return c.app.setSecretScope(c.ctx, bob, in, "9", signing.Scope{}) }},
		"pause signing":       {store.RoleDeveloper, func(in store.Membership) error { return c.app.pauseSigning(c.ctx, bob, in, true) }},
		"ask for an approval": {store.RoleDeveloper, func(in store.Membership) error { return c.app.requireApproval(c.ctx, bob, in, "101", true) }},
		"delete a secret":     {store.RoleDeveloper, func(in store.Membership) error { return c.app.deleteBuildSecret(c.ctx, bob, in, "9") }},
		"add a host": {store.RoleDeveloper, func(in store.Membership) error {
			_, err := c.app.addBuildHost(c.ctx, bob, in, "mac", store.OSMacOS)
			return err
		}},
		"revoke a host":              {store.RoleDeveloper, func(in store.Membership) error { return c.app.revokeBuildHost(c.ctx, bob, in, "9") }},
		"rename":                     {store.RoleAdmin, func(in store.Membership) error { return c.app.renameWorkspace(c.ctx, bob, in, "Other") }},
		"show commit statuses":       {store.RoleDeveloper, func(in store.Membership) error { return c.app.allowCommitStatuses(c.ctx, bob, in, "101", true) }},
		"allow a source repository":  {store.RoleDeveloper, func(in store.Membership) error { return c.app.allowSource(c.ctx, bob, in, "101", "102") }},
		"remove a source repository": {store.RoleDeveloper, func(in store.Membership) error { return c.app.disallowSource(c.ctx, bob, in, "101", "102") }},
		"remove a repository":        {store.RoleDeveloper, func(in store.Membership) error { return c.app.removeRepository(c.ctx, bob, in, "9") }},
		"see invitations":            {store.RoleDeveloper, func(in store.Membership) error { _, err := c.app.sentInvitations(c.ctx, in); return err }},
		"withdraw invitations":       {store.RoleDeveloper, func(in store.Membership) error { return c.app.withdrawInvitation(c.ctx, bob, in, "9") }},
		"see the audit log":          {store.RoleDeveloper, func(in store.Membership) error { _, err := c.app.workspaceEvents(c.ctx, in, ""); return err }},
		// These would refuse a wrong member, name or role with a code of their own.
		"remove a member": {store.RoleDeveloper, func(in store.Membership) error { return c.app.removeMember(c.ctx, bob, in, "999") }},
		"change a role": {store.RoleDeveloper, func(in store.Membership) error {
			_, err := c.app.setMemberRole(c.ctx, bob, in, "999", cloudapi.RoleViewer)
			return err
		}},
		"invite": {store.RoleDeveloper, func(in store.Membership) error {
			_, err := c.app.invite(c.ctx, bob, in, cloudapi.Invite{Login: "bad name"})
			return err
		}},
		"delete the workspace": {store.RoleAdmin, func(in store.Membership) error { return c.app.deleteWorkspace(c.ctx, bob, in, "Other") }},
		"convert the workspace": {store.RoleAdmin, func(in store.Membership) error {
			_, err := c.app.convertWorkspace(c.ctx, bob, in, "Other")
			return err
		}},
		"export the workspace": {store.RoleAdmin, func(in store.Membership) error { _, err := c.app.exportWorkspace(c.ctx, in); return err }},
		"remove an owner":      {store.RoleAdmin, func(in store.Membership) error { return c.app.removeMember(c.ctx, bob, in, alice) }},
	} {
		in := c.in
		in.Role = tc.below
		if err := tc.do(in); cloudapi.CodeOf(err) != cloudapi.CodeForbiddenRole {
			t.Errorf("%s as %s: %v", name, tc.below, err)
		}
	}
	if got, err := c.store.BuildByID(c.ctx, c.in.ID, idOf(build)); err != nil || got.Status.Terminal() {
		t.Errorf("a viewer ended a build: %+v, %v", got, err)
	}
}

func (c *refusalCase) trigger(pattern string) error {
	return c.app.addTriggers(c.ctx, c.user, c.in, cloudapi.StartBuilds{RepositoryID: "101", Targets: []string{"linux_x64"}}, store.RefTag, pattern)
}

func (c *refusalCase) host(name string) error {
	_, err := c.app.addBuildHost(c.ctx, c.user, c.in, name, store.OSMacOS)
	return err
}

// TestOperationsAnswerWithRefusals keeps handlers of builds and workspaces from refusing with a page alone, which an API could not pass on.
func TestOperationsAnswerWithRefusals(t *testing.T) {
	for _, name := range []string{"build_handlers.go", "build_operations.go", "build_hosts.go", "build_signing.go", "build_triggers.go", "workspaces.go", "workspace_operations.go", "sign_in_operations.go", "source_repositories.go", "exit_handlers.go", "exit_operations.go", "exit_export.go", "terms.go"} {
		inspect(t, name, func(function string, call *ast.CallExpr) {
			// signedInUser answers before an operation: a form that expired, or too many of them.
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "fail" && function != "signedInUser" {
				t.Errorf("%s: %s refuses without a code", name, function)
			}
		})
	}
}

// refusalCodes returns the names of the codes in this package and in the store, whose quotas have codes too.
func refusalCodes(t *testing.T) map[string]bool {
	t.Helper()
	codes := map[string]bool{}
	for _, pattern := range []string{"*.go", "../store/*.go"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if selector, ok := n.(*ast.SelectorExpr); ok {
					// CodeOf is a function, and Code the type.
					from, ok := selector.X.(*ast.Ident)
					if name := selector.Sel.Name; ok && from.Name == "cloudapi" && strings.HasPrefix(name, "Code") && name != "Code" && name != "CodeOf" {
						codes[name] = true
					}
				}
				return true
			})
		}
	}
	if len(codes) == 0 {
		t.Fatal("found no refusals")
	}
	return codes
}

// refusalNames returns the names of the codes with a status.
func refusalNames(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "refusals.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	ast.Inspect(file, func(n ast.Node) bool {
		if entry, ok := n.(*ast.KeyValueExpr); ok {
			if code, ok := entry.Key.(*ast.SelectorExpr); ok {
				names = append(names, code.Sel.Name)
			}
		}
		return true
	})
	return names
}

func inspect(t *testing.T, name string, visit func(function string, call *ast.CallExpr)) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(function, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				visit(function.Name.Name, call)
			}
			return true
		})
	}
}

// A refusal by GitHub keeps its cause, so a page can ask for a new sign-in.
func TestEndedAuthorizationIsStillARefusal(t *testing.T) {
	err := unconfirmed("GitHub did not answer.", errReauthorize)
	var refused *cloudapi.Error
	if !needsSignIn(err) || !errors.As(err, &refused) || refused.Status != http.StatusBadGateway {
		t.Fatalf("error = %v", err)
	}
}
