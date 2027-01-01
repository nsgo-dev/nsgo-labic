package store

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestMemoryDeviceMessages(t *testing.T)   { testDeviceMessages(t, NewMemory()) }
func TestPostgresDeviceMessages(t *testing.T) { testDeviceMessages(t, testStore(t)) }

func testDeviceMessages(t *testing.T, st Store) {
	c := newEventCase(t, st)
	ended, approval := cloudapi.EventBuildEnded, cloudapi.EventApprovalNeeded
	team, err := st.CreateWorkspace(c.ctx, c.user.ID, "Team", c.now)
	c.must(err)
	developer, err := st.UpsertUser(c.ctx, 510, "developer", "", "")
	c.must(err)
	invitation, err := st.Invite(c.ctx, Invitation{WorkspaceID: team.ID, GitHubID: developer.GitHubID, Role: RoleDeveloper, ExpiresAt: c.now.Add(time.Hour)})
	c.must(err)
	_, err = st.AcceptInvitation(c.ctx, invitation.ID, developer, -1, c.now)
	c.must(err)
	tokens := map[string]APIToken{}
	device := func(user int64, id, platform string, at time.Time, events ...string) {
		t.Helper()
		if _, ok := tokens[id]; !ok {
			token, err := st.CreateAPIToken(c.ctx, "hash-"+id, APIToken{UserID: user, Name: id, Client: "app", Scopes: []string{"read"}, CreatedAt: c.now, LastUsedAt: c.now, ExpiresAt: c.now.Add(24 * time.Hour)})
			c.must(err)
			tokens[id] = token
		}
		c.must(st.SaveAPIDevice(c.ctx, APIDevice{
			ID: id, UserID: user, TokenID: tokens[id].ID, Platform: platform, Environment: "sandbox", PushToken: "push-" + id, Language: "ja", Events: append([]string{}, events...), RegisteredAt: at,
		}))
	}
	build := func(workspace, user int64, status BuildStatus) Build {
		t.Helper()
		b, err := c.build(func(b *Build) {
			b.WorkspaceID, b.UserID = workspace, user
			if status == BuildAwaitingApproval {
				b.Status = status
			}
		})
		c.must(err)
		if status != BuildAwaitingApproval && status != BuildQueued {
			b, _, err = st.FinishBuild(c.ctx, b.ID, status, "", c.now)
			c.must(err)
		}
		return b
	}
	claim := func() (DeviceMessage, error) { return st.ClaimDeviceMessage(c.ctx, c.now, c.now.Add(time.Minute)) }
	queue := func() {
		t.Helper()
		c.must(st.QueueDeviceMessages(c.ctx, []string{"ios"}, c.now.Add(-time.Hour), c.now))
	}
	take := func(what string, want ...string) {
		t.Helper()
		queue()
		queue()
		got := []string{}
		for {
			m, err := claim()
			if errors.Is(err, ErrNotFound) {
				break
			}
			c.must(err)
			if m.Attempts != 1 || m.Device.PushToken != "push-"+m.Device.ID || m.Device.Language != "ja" || !m.CreatedAt.Equal(c.now) {
				t.Errorf("%s: message %+v", what, m)
			}
			got = append(got, m.Device.ID+" "+m.Event+" "+strconv.FormatInt(m.Build.ID, 10))
			c.must(st.EndDeviceMessage(c.ctx, m.ID, true, c.now))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", what, got, want)
		}
	}
	about := func(device, event string, b Build) string {
		return device + " " + event + " " + strconv.FormatInt(b.ID, 10)
	}

	before := build(team.ID, developer.ID, BuildFailed)
	c.now = c.now.Add(time.Minute)
	device(c.user.ID, "owner", "ios", c.now, ended, approval)
	device(developer.ID, "worker", "ios", c.now, ended, approval)
	take("a build that ended before")

	good, bad, broken := build(team.ID, developer.ID, BuildSucceeded), build(team.ID, developer.ID, BuildFailed), build(team.ID, developer.ID, BuildError)
	build(team.ID, developer.ID, BuildCancelled)
	build(team.ID, developer.ID, BuildQueued)
	waits := build(team.ID, developer.ID, BuildAwaitingApproval)
	take("first", about("worker", ended, good), about("worker", ended, bad), about("worker", ended, broken), about("owner", approval, waits))
	take("again")

	// A phone that stops listening to an event and starts again hears nothing of the time between.
	device(developer.ID, "worker", "ios", c.now, approval)
	between := build(team.ID, developer.ID, BuildFailed)
	take("an event nobody asked for")
	c.now = c.now.Add(time.Minute)
	device(developer.ID, "worker", "ios", c.now, ended, approval)
	take("an event asked for later")
	after := build(team.ID, developer.ID, BuildFailed)
	// Registering again, as at every start of the app, loses nothing.
	c.now = c.now.Add(time.Minute)
	device(developer.ID, "worker", "ios", c.now, ended)
	take("registered again", about("worker", ended, after))

	device(developer.ID, "worker", "android", c.now, ended)
	build(team.ID, developer.ID, BuildFailed)
	take("a platform without a key")
	device(developer.ID, "worker", "ios", c.now, ended)

	// The approval came before the message went out.
	late := build(team.ID, developer.ID, BuildAwaitingApproval)
	queue()
	_, err = st.ApproveBuild(c.ctx, late.ID, "owner", c.now)
	c.must(err)
	for {
		m, err := claim()
		if errors.Is(err, ErrNotFound) {
			break
		}
		c.must(err)
		if m.Build.ID == late.ID {
			t.Errorf("a message about a build that is approved: %+v", m)
		}
		c.must(st.EndDeviceMessage(c.ctx, m.ID, true, c.now))
	}

	retried := build(team.ID, developer.ID, BuildFailed)
	queue()
	m, err := claim()
	c.must(err)
	if _, err := claim(); !errors.Is(err, ErrNotFound) {
		t.Errorf("claimed twice: %v", err)
	}
	c.must(st.RetryDeviceMessage(c.ctx, m.ID, c.now))
	if m, err = claim(); err != nil || m.Attempts != 2 || m.Build.ID != retried.ID {
		t.Errorf("second try %+v, %v", m, err)
	}
	c.must(st.RetryDeviceMessage(c.ctx, m.ID, c.now))
	c.must(st.PruneEvents(c.ctx, c.now.Add(time.Second), c.now.Add(-time.Hour)))
	if _, err := claim(); !errors.Is(err, ErrNotFound) {
		t.Errorf("an old message is still due: %v", err)
	}

	gone := build(team.ID, developer.ID, BuildFailed)
	queue()
	c.must(st.DropPushToken(c.ctx, "android", "push-worker"))
	c.must(st.DropPushToken(c.ctx, "ios", "push-worker"))
	if _, err := claim(); !errors.Is(err, ErrNotFound) {
		t.Errorf("a message to a device that is gone: %v", err)
	}
	if devices, err := st.APIDevicesByUser(c.ctx, developer.ID); err != nil || len(devices) != 0 {
		t.Errorf("devices = %+v, %v", devices, err)
	}
	c.now = c.now.Add(time.Minute)
	device(developer.ID, "worker", "ios", c.now, ended)
	take("the same phone again")
	_, _, _ = before, between, gone
}
