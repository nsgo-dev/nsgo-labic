package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/mail"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type fakeMailer struct {
	sent  []mail.Message
	tries int
	err   error
	// stop ends the server while a message is on its way.
	stop func()
}

func (f *fakeMailer) Send(ctx context.Context, m mail.Message) error {
	f.tries++
	if f.stop != nil {
		f.stop()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, m)
	return nil
}

// take returns the subjects of the messages since the last call.
func (f *fakeMailer) take() []string {
	subjects := []string{}
	for _, m := range f.sent {
		subjects = append(subjects, m.Subject)
	}
	f.sent = nil
	return subjects
}

// mailHarness sends mail, and alice has confirmed her address.
func mailHarness(t *testing.T, h *buildHarness) *fakeMailer {
	t.Helper()
	mailer := &fakeMailer{}
	h.app.UseMail(mailer)
	h.app.now = func() time.Time { return h.clock }
	h.confirm(t, "alice")
	return mailer
}

func (b *buildHarness) confirm(t *testing.T, login string) {
	t.Helper()
	ctx := context.Background()
	user, err := b.store.UserByLogin(ctx, login)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.store.SetPendingEmail(ctx, user.ID, login+"@example.com", "code", b.clock.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.store.ConfirmEmail(ctx, user.ID, "code", 1, b.clock); err != nil || !ok {
		t.Fatalf("confirm = %v, %v", ok, err)
	}
}

func TestFailedBuildSendsOneMessage(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	mailer := mailHarness(t, h)
	h.app.endBuild(ctx, h.start(t).ID, store.BuildSucceeded, "")
	failed := h.start(t)
	h.app.endBuild(ctx, failed.ID, store.BuildFailed, "secret detail")
	h.app.workOutbox(ctx)
	if len(mailer.sent) != 1 {
		t.Fatalf("sent = %q", mailer.take())
	}
	m, page := mailer.sent[0], "http://example.test/builds/"+apiID(failed.ID)
	if m.To != "alice@example.com" || m.Subject != "Build "+apiID(failed.ID)+" failed: acme/one" || !strings.Contains(m.Body, page+"\n") || !strings.Contains(m.Body, "http://example.test/account#email") {
		t.Fatalf("message = %+v", m)
	}
	if strings.Contains(m.Body, "secret detail") || strings.Contains(m.Body, "?") {
		t.Fatalf("the message holds a detail or a link with a query: %s", m.Body)
	}
	if resp, err := http.Get(h.server.URL + "/builds/" + apiID(failed.ID)); err != nil || resp.Request.URL.Path != "/login" {
		t.Fatalf("the page of the link needs no sign-in: %v", err)
	}
	mailer.take()
	again := h.another(t)
	again.UseMail(mailer)
	for range 3 {
		h.clock = h.clock.Add(time.Hour)
		h.app.workOutbox(ctx)
		again.workOutbox(ctx)
	}
	if subjects := mailer.take(); len(subjects) != 0 {
		t.Fatalf("sent again: %q", subjects)
	}
}

func TestMailIsTriedAgain(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	mailer := mailHarness(t, h)
	fail := func() {
		t.Helper()
		h.app.endBuild(ctx, h.start(t).ID, store.BuildFailed, "")
	}
	mailer.err = errors.New("421 try later")
	fail()
	fail()
	h.app.workOutbox(ctx)
	if mailer.tries != 1 {
		t.Fatalf("%d tries of a server that is down", mailer.tries)
	}
	h.app.workOutbox(ctx)
	h.app.workOutbox(ctx)
	if mailer.tries != 2 {
		t.Fatalf("%d tries within one moment", mailer.tries)
	}
	mailer.err = nil
	h.clock = h.clock.Add(5 * time.Minute)
	h.app.workOutbox(ctx)
	if subjects := mailer.take(); len(subjects) != 2 {
		t.Fatalf("sent = %q", subjects)
	}

	mailer.err = fmt.Errorf("%w: 550 no such mailbox", mail.ErrRefused)
	fail()
	fail()
	mailer.tries = 0
	h.app.workOutbox(ctx)
	if mailer.tries != 2 {
		t.Fatalf("one refused message held the others: %d tries", mailer.tries)
	}
	mailer.err = nil
	h.clock = h.clock.Add(time.Hour)
	h.app.workOutbox(ctx)
	if subjects := mailer.take(); len(subjects) != 0 {
		t.Fatalf("a refused message was sent again: %q", subjects)
	}
}

func TestStoppingFinishesTheMessageOnItsWay(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	mailer := mailHarness(t, h)
	for range 2 {
		h.app.endBuild(t.Context(), h.start(t).ID, store.BuildFailed, "")
	}
	ctx, cancel := context.WithCancel(t.Context())
	mailer.stop = cancel
	h.app.RunOutbox(ctx)
	mailer.stop = nil
	if len(mailer.sent) != 1 {
		t.Fatalf("sent while stopping: %q", mailer.take())
	}
	h.clock = h.clock.Add(time.Hour)
	h.another(t).workOutbox(t.Context())
	if len(mailer.sent) != 1 {
		t.Fatalf("a server without mail sent %q", mailer.take())
	}
	h.app.workOutbox(t.Context())
	if len(mailer.sent) != 2 || mailer.sent[0].ID == mailer.sent[1].ID {
		t.Fatalf("sent = %+v", mailer.sent)
	}
}

func TestMailHoldsNamesAsOneLine(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	n := h.app.buildMessage(store.Build{
		ID: 5, Repository: "acme/one\r\nBcc: all@example.com", RefKind: store.RefBranch, Ref: "a\u2028b\u202ec\x00\n\nVisit http://evil.example", CommitSHA: pushedCommit, Target: "web", Status: store.BuildError,
	})
	if strings.ContainsAny(n.Subject, "\r\n") || n.Subject != "Build 5 could not run: acme/one  Bcc: all@example.com" {
		t.Fatalf("subject = %q", n.Subject)
	}
	if !strings.Contains(n.Body, "(branch a bc  Visit http://evil.example, commit ccccccc)") || !strings.Contains(n.Body, "could not run and was not charged. The page of the build says why.") {
		t.Fatalf("body = %q", n.Body)
	}
	if got := oneLine(strings.Repeat("x", 500)); len(got) != 103 {
		t.Fatalf("a long name has %d characters", len(got))
	}
}

func TestCreditMessages(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	mailer := mailHarness(t, h)
	alice, _ := h.store.UserByLogin(ctx, "alice")
	spend := func(credits int64) {
		t.Helper()
		b, err := h.store.CreateBuild(ctx, store.Build{WorkspaceID: h.workspaceID, UserID: alice.ID, RepositoryGitHubID: 101, Repository: "acme/one", Target: "web", HostOS: store.OSLinux, Pool: store.PoolPlatform, CreditsPerMinute: credits},
			store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 1}, buildPeriodStart(h.clock), h.clock)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.LaunchNextBuild(ctx, h.workspaceID, store.Launch{WorkspaceMax: 9, PlatformMax: 9, TokenHash: apiID(b.ID), RunnerSuffix: "aa"}, h.clock); err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.ClaimBuild(ctx, apiID(b.ID), "session-"+apiID(b.ID), h.clock.Add(-30*time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.store.FinishBuild(ctx, b.ID, store.BuildSucceeded, "", h.clock); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want ...string) {
		t.Helper()
		h.clock = h.clock.Add(time.Minute)
		h.app.workOutbox(ctx)
		h.app.workOutbox(ctx)
		if got := mailer.take(); !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	workspace, _ := h.store.WorkspaceByID(ctx, h.workspaceID)
	level := func(percent int) string {
		return fmt.Sprintf("%d%% of the build credits of %s are used", percent, workspace.Name)
	}
	spend(479)
	expect()
	spend(1)
	expect(level(80))
	spend(10)
	expect()
	spend(200)
	expect(level(100))
	spend(10)
	expect()
	// A larger plan has levels of its own, and a new month starts again.
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "team"); err != nil {
		t.Fatal(err)
	}
	spend(2600)
	expect(level(80))
	h.clock = h.clock.AddDate(0, 1, 0)
	expect()
	spend(3300)
	expect(level(80))
}

func TestCreditMessagesGoToAdmins(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	mailer := mailHarness(t, h)
	alice, _ := h.store.UserByLogin(ctx, "alice")
	team, err := h.store.CreateWorkspace(ctx, alice.ID, "Team", h.clock)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetWorkspacePlan(ctx, team.ID, "free"); err != nil {
		t.Fatal(err)
	}
	for id, role := range map[int64]store.Role{2: store.RoleAdmin, 3: store.RoleDeveloper} {
		login := string(role)
		user, _ := h.store.UpsertUser(ctx, id, login, "", "")
		invitation, err := h.store.Invite(ctx, store.Invitation{WorkspaceID: team.ID, GitHubID: id, Role: role, ExpiresAt: h.clock.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.AcceptInvitation(ctx, invitation.ID, user, -1, h.clock); err != nil {
			t.Fatal(err)
		}
		h.confirm(t, login)
	}
	if err := h.app.queuePaymentMessage(ctx, team, plans.ForWorkspace(team)); err != nil {
		t.Fatal(err)
	}
	h.app.workOutbox(ctx)
	to := []string{}
	for _, m := range mailer.sent {
		to = append(to, m.To)
	}
	slices.Sort(to)
	if !slices.Equal(to, []string{"admin@example.com", "alice@example.com"}) {
		t.Fatalf("sent to %q", to)
	}
}

func TestFailedPaymentSendsOneMessage(t *testing.T) {
	h, fake := newStripeHarness(t, false)
	ctx := context.Background()
	if err := h.store.SetStripeCustomer(ctx, h.workspaceID, "cus_1", false); err != nil {
		t.Fatal(err)
	}
	mailer := mailHarness(t, h)
	state := func(kind, status string, want int) {
		t.Helper()
		fake.subscriptions = subscription(status, "price_team", 0)
		if got := h.stripeEvent(t, kind, `{"customer":"cus_1"}`, "whsec", false); got != http.StatusNoContent {
			t.Fatalf("%s = %d", kind, got)
		}
		h.app.workOutbox(ctx)
		if got := mailer.take(); len(got) != want || want > 0 && !strings.HasPrefix(got[0], "A payment for ") {
			t.Fatalf("%s: sent %q", kind, got)
		}
	}
	state("customer.subscription.updated", "active", 0)
	state("invoice.payment_failed", "past_due", 1)
	state("customer.subscription.updated", "past_due", 0)
	h.clock = h.clock.AddDate(0, 0, 3)
	state("invoice.payment_failed", "past_due", 0)
	state("invoice.paid", "active", 0)
	h.clock = h.clock.AddDate(0, 1, 0)
	state("invoice.payment_failed", "past_due", 1)
}

func TestExpiringCertificateMessages(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	mailer := mailHarness(t, h)
	h.start(t) // The repository joins the workspace.
	h.app.workOutbox(ctx)
	mailer.take()
	save := func(ends time.Time) {
		t.Helper()
		if err := h.store.SetBuildSecret(ctx, store.BuildSecret{WorkspaceID: h.workspaceID, RepositoryGitHubID: 101, Kind: "file", Name: "codesign.pfx", Ciphertext: []byte("x"), ExpiresAt: &ends, UpdatedAt: h.clock}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(when string, want int) {
		t.Helper()
		for range 3 {
			h.app.workOutbox(ctx)
			h.clock = h.clock.Add(time.Hour)
		}
		sent := slices.Clone(mailer.sent)
		if got := mailer.take(); len(got) != want {
			t.Fatalf("%s: sent %q", when, got)
		}
		for _, m := range sent {
			if !strings.HasPrefix(m.Subject, "A signing credential of acme/one expires on ") || !strings.Contains(m.Body, "http://example.test/signing?repository=101") {
				t.Fatalf("%s: %+v", when, m)
			}
		}
	}
	ends := h.clock.AddDate(0, 0, 40)
	save(ends)
	expect("40 days before", 0)
	h.clock = ends.AddDate(0, 0, -30)
	expect("30 days before", 1)
	h.clock = ends.AddDate(0, 0, -10)
	expect("10 days before", 0)
	h.clock = ends.AddDate(0, 0, -7)
	expect("7 days before", 1)
	save(ends.AddDate(1, 0, 0))
	expect("after a new certificate", 0)
	h.clock = ends.AddDate(1, 0, -20)
	expect("a year later", 1)
	h.clock = ends.AddDate(1, 0, 1)
	expect("after its end", 0)
}

func TestMemberConfirmsAnAddress(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	if _, page := h.get(t, "/account"); strings.Contains(page, "Your email") {
		t.Fatal("a deployment without mail asks for an address")
	}
	if got := h.send(t, "/workspace/email", url.Values{"address": {"a@example.com"}}); got != http.StatusNotFound {
		t.Fatalf("an address without mail = %d", got)
	}
	mailer := &fakeMailer{}
	h.app.UseMail(mailer)
	h.app.now = func() time.Time { return h.clock }
	for _, address := range []string{"", "a", "Alice <a@example.com>", "a@example.com, b@example.com", "a@example.com\r\nBcc: b@example.com", strings.Repeat("a", 250) + "@example.com"} {
		if got := h.send(t, "/workspace/email", url.Values{"address": {address}}); got != http.StatusBadRequest {
			t.Errorf("%q = %d", address, got)
		}
	}
	if mailer.tries != 0 {
		t.Fatal("something was sent to a bad address")
	}
	mailer.err = errors.New("421 try later")
	if got := h.send(t, "/workspace/email", url.Values{"address": {"a@example.com"}}); got != http.StatusBadGateway {
		t.Fatalf("an address while the mail server is down = %d", got)
	}
	if _, page := h.get(t, "/account"); strings.Contains(page, "Code sent to") {
		t.Fatal("the page asks for a code that was not sent")
	}
	mailer.err = nil
	if got := h.send(t, "/workspace/email", url.Values{"address": {"a@example.com"}}); got != http.StatusSeeOther || len(mailer.sent) != 1 || mailer.sent[0].To != "a@example.com" {
		t.Fatalf("address = %d, sent %+v", got, mailer.sent)
	}
	code := regexp.MustCompile(`(?m)^[A-Z2-7]{8}$`).FindString(mailer.sent[0].Body)
	mailer.take()
	if _, page := h.get(t, "/account"); !strings.Contains(page, "Code sent to a@example.com") || code == "" || strings.Contains(page, code) {
		t.Fatalf("the page does not ask for the code %q, or shows it", code)
	}
	h.app.endBuild(ctx, h.start(t).ID, store.BuildFailed, "")
	h.app.workOutbox(ctx)
	if got := mailer.take(); len(got) != 0 {
		t.Fatalf("an address got mail before it was confirmed: %q", got)
	}
	confirm := func(code string) int { return h.send(t, "/workspace/email/confirm", url.Values{"code": {code}}) }
	h.clock = h.clock.Add(time.Minute) // What failed before the address was there is no news.
	if got := confirm("WRONG"); got != http.StatusBadRequest {
		t.Fatalf("wrong code = %d", got)
	}
	if got := confirm(" " + strings.ToLower(code) + " "); got != http.StatusSeeOther {
		t.Fatalf("code = %d", got)
	}
	h.clock = h.clock.Add(time.Minute)
	fail := func() []string {
		h.app.endBuild(ctx, h.start(t).ID, store.BuildFailed, "")
		h.app.workOutbox(ctx)
		return mailer.take()
	}
	if got := fail(); len(got) != 1 {
		t.Fatalf("sent = %q", got)
	}
	if got := h.send(t, "/workspace/email/choices", url.Values{"workspace_mail": {"on"}}); got != http.StatusSeeOther {
		t.Fatalf("choices = %d", got)
	}
	if got := fail(); len(got) != 0 {
		t.Fatalf("mail that was turned off: %q", got)
	}
	if got := h.send(t, "/workspace/email/delete", nil); got != http.StatusSeeOther {
		t.Fatalf("delete = %d", got)
	}
	if got := h.send(t, "/workspace/email/choices", nil); got != http.StatusNotFound {
		t.Fatalf("choices without an address = %d", got)
	}
	if _, page := h.get(t, "/account"); strings.Contains(page, "a@example.com") {
		t.Fatal("the page still shows the deleted address")
	}
}

func TestCodesAreLimited(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	mailer := &fakeMailer{}
	h.app.UseMail(mailer)
	alice, _ := h.store.UserByLogin(ctx, "alice")
	bob, _ := h.store.UpsertUser(ctx, 2, "bob", "", "")
	for i := range 2 * emailCodesAtOnce {
		// Two people write to one mailbox, each a minute after the last time.
		h.app.now = func() time.Time { return h.clock.Add(time.Duration(i) * emailCodeWait) }
		err := h.app.setEmail(ctx, []store.User{alice, bob}[i%2], "stranger@example.com", i18n.English)
		if want := i < emailCodesAtOnce; (err == nil) != want || !want && cloudapi.CodeOf(err) != cloudapi.CodeRateLimited {
			t.Fatalf("code %d = %v", i, err)
		}
	}
	if len(mailer.sent) != emailCodesAtOnce {
		t.Fatalf("%d codes for one mailbox", len(mailer.sent))
	}
}

func TestOneCodeAMinute(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	mailer := &fakeMailer{}
	h.app.UseMail(mailer)
	h.app.now = func() time.Time { return h.clock }
	send := func() int { return h.send(t, "/workspace/email", url.Values{"address": {"a@example.com"}}) }

	// A second click while the message is on its way sends nothing, and a browser that leaves does not stop the first.
	user, err := h.store.UserByLogin(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	ctx, leave := context.WithCancel(t.Context())
	second := 0
	mailer.stop = func() {
		mailer.stop = nil
		second = send()
		leave()
	}
	if err := h.app.setEmail(ctx, user, "a@example.com", i18n.English); err != nil || second != http.StatusTooManyRequests || len(mailer.sent) != 1 {
		t.Fatalf("code = %v, second click = %d, sent %d", err, second, len(mailer.sent))
	}
	if _, page := h.get(t, "/account"); !strings.Contains(page, "Code sent to a@example.com") || !strings.Contains(page, `data-wait="60"`) {
		t.Fatal("the page does not ask for the code, or does not say how long to wait")
	}

	h.clock = h.clock.Add(59*time.Second + time.Millisecond)
	if _, page := h.get(t, "/account"); send() != http.StatusTooManyRequests || !strings.Contains(page, `data-wait="1"`) {
		t.Fatal("another code after 59 seconds")
	}
	h.clock = h.clock.Add(time.Second)
	if _, page := h.get(t, "/account"); strings.Contains(page, "data-wait") {
		t.Fatal("the page waits for longer than a minute")
	}
	// What could not be sent can be tried again at once.
	mailer.err = errors.New("421 try later")
	if got := send(); got != http.StatusBadGateway {
		t.Fatalf("a code while the mail server is down = %d", got)
	}
	mailer.err = nil
	if got := send(); got != http.StatusSeeOther || len(mailer.sent) != 2 {
		t.Fatalf("the next try = %d, sent %d", got, len(mailer.sent))
	}
}
