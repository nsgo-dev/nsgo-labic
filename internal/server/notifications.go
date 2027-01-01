package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/mail"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	mailTime, mailLease = 45 * time.Second, 2 * time.Minute
	// certificateNotice and lastCertificateNotice are how long before its end admins hear about a credential.
	certificateNotice     = 30 * 24 * time.Hour
	lastCertificateNotice = 7 * 24 * time.Hour
	mailDate              = "2 January 2006"
)

type mailer interface {
	Send(ctx context.Context, m mail.Message) error
}

// UseMail turns notifications on.
func (s *Server) UseMail(m mailer) { s.mailer = m }

// oneLine makes a name from a customer fit into a line of a message. It drops characters that nobody sees or that change the order of the text around them, and turns the end of a line into a space.
func oneLine(text string) string {
	const most = 100
	out := []rune{}
	for _, r := range text {
		if unicode.IsSpace(r) {
			r = ' '
		}
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			continue
		}
		if len(out) == most {
			return string(out) + "..."
		}
		out = append(out, r)
	}
	return string(out)
}

// message builds a notification out of a subject, the page to open and paragraphs. Pages need a sign-in, so the link is useless to anyone else.
func (s *Server) message(workspaceID, userID int64, event, subject, page string, paragraphs ...string) store.Notification {
	paragraphs = append(paragraphs, s.cfg.BaseURL+page, "You can turn off these messages in "+oneLine(s.cfg.Brand)+": "+s.cfg.BaseURL+"/account#email")
	return store.Notification{WorkspaceID: workspaceID, UserID: userID, Event: event, Subject: subject, Body: strings.Join(paragraphs, "\n\n") + "\n"}
}

// queueNotifications records a message for each event that has none yet. It finds the events in what is stored, so none is lost when a process stops, and the database keeps one message for each person and event.
func (s *Server) queueNotifications(ctx context.Context) error {
	if s.mailer == nil {
		return nil
	}
	now := s.now()
	builds, err := s.store.UnreportedBuilds(ctx, now.Add(-sendWindow))
	if err != nil {
		return err
	}
	for _, build := range builds {
		if err := s.store.QueueNotification(ctx, s.buildMessage(build), now); err != nil {
			return err
		}
	}
	if err := s.queueApprovalMessages(ctx, now); err != nil {
		return err
	}
	since := now.Add(-sendWindow)
	// A minute of overlap covers builds that were stored late.
	if last := s.outbox.credits.Add(-time.Minute); last.After(since) {
		since = last
	}
	workspaces, err := s.store.ChargedWorkspaces(ctx, since)
	if err != nil {
		return err
	}
	for _, id := range workspaces {
		if err := s.queueCreditMessage(ctx, id, now); err != nil {
			return err
		}
	}
	s.outbox.credits = now
	if now.Sub(s.outbox.certificates) < time.Hour {
		return nil
	}
	if err := s.queueCertificateMessages(ctx, now); err != nil {
		return err
	}
	s.outbox.certificates = now
	return nil
}

// buildMessage leaves the reason out, because the build's own program can write it.
func (s *Server) buildMessage(build store.Build) store.Notification {
	subject, sentence := "Build %d failed: %s", "Your build of %s (%s, commit %.7s) for %s failed."
	if build.Status == store.BuildError {
		subject, sentence = "Build %d could not run: %s", "Your build of %s (%s, commit %.7s) for %s could not run and was not charged. The page of the build says why."
	}
	repository, source := oneLine(build.Repository), oneLine(build.Ref)
	if build.RefKind != "" {
		source = build.RefKind + " " + source
	}
	return s.message(build.WorkspaceID, build.UserID, store.BuildEvent(build.ID),
		fmt.Sprintf(subject, build.ID, repository), "/builds/"+apiID(build.ID),
		fmt.Sprintf(sentence, repository, source, build.CommitSHA, build.Target))
}

func (s *Server) queueCreditMessage(ctx context.Context, workspaceID int64, now time.Time) error {
	workspace, err := s.store.WorkspaceByID(ctx, workspaceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil // The workspace was deleted.
	}
	if err != nil {
		return err
	}
	plan, period := plans.ForWorkspace(workspace), buildPeriodStart(now)
	if plan.Credits <= 0 {
		return nil
	}
	usage, err := s.store.BuildUsage(ctx, workspaceID, period)
	if err != nil {
		return err
	}
	used, level := usage.Credits-usage.PrepaidUsed, 100
	if used < plan.Credits {
		level = 80
	}
	if used*100 < plan.Credits*80 {
		return nil
	}
	returns := period.AddDate(0, 1, 0).Format(mailDate)
	next := "They return on " + returns + "."
	switch {
	case level == 80:
	case usage.Balance > 0:
		next = fmt.Sprintf("Builds now use the %d prepaid credits. The credits of the plan return on %s.", usage.Balance, returns)
	default:
		next = "New builds are refused until the credits return on " + returns + ". An owner can buy credits or choose a larger plan."
	}
	name := oneLine(workspace.Name)
	// The plan's credits are part of the event, because a larger plan has levels of its own.
	event := fmt.Sprintf("credits:%d:%s:%d:%d", workspaceID, period.Format("2006-01"), plan.Credits, level)
	return s.store.QueueNotification(ctx, s.message(workspaceID, 0, event,
		fmt.Sprintf("%d%% of the build credits of %s are used", level, name), "/billing",
		fmt.Sprintf("The workspace %s has used %d of the %d credits that its plan includes this month. %s", name, used, plan.Credits, next)), now)
}

func (s *Server) queueCertificateMessages(ctx context.Context, now time.Time) error {
	secrets, err := s.store.ExpiringBuildSecrets(ctx, now, now.Add(certificateNotice))
	if err != nil {
		return err
	}
	for _, secret := range secrets {
		workspace, err := s.store.WorkspaceByID(ctx, secret.WorkspaceID)
		if errors.Is(err, store.ErrNotFound) {
			continue // It was deleted since.
		}
		if err != nil {
			return err
		}
		repos, err := s.store.WorkspaceRepositories(ctx, secret.WorkspaceID)
		if err != nil {
			return err
		}
		repository := "a repository"
		for _, repo := range repos {
			if repo.GitHubID == secret.RepositoryGitHubID {
				repository = oneLine(repo.FullName)
			}
		}
		notice := 30
		if secret.ExpiresAt.Sub(now) <= lastCertificateNotice {
			notice = 7
		}
		label, ends := repoSecret{BuildSecret: secret}.Label(), secret.ExpiresAt.UTC().Format(mailDate)
		event := fmt.Sprintf("certificate:%d:%d:%d", secret.ID, secret.ExpiresAt.Unix(), notice)
		err = s.store.QueueNotification(ctx, s.message(secret.WorkspaceID, 0, event,
			fmt.Sprintf("A signing credential of %s expires on %s", repository, ends), "/signing?repository="+apiID(secret.RepositoryGitHubID),
			fmt.Sprintf("%s\nRepository: %s\nWorkspace: %s\nExpires: %s", label, repository, oneLine(workspace.Name), ends),
			"Builds cannot sign with it after that day. Upload a new one before."), now)
		if err != nil {
			return err
		}
	}
	return nil
}

// queuePaymentMessage tells the admins of a workspace about a payment that failed.
func (s *Server) queuePaymentMessage(ctx context.Context, workspace store.Workspace, plan plans.Plan) error {
	if s.mailer == nil {
		return nil
	}
	now, name := s.now(), oneLine(workspace.Name)
	event := fmt.Sprintf("payment:%d:%s", workspace.ID, now.UTC().Format(time.DateOnly))
	return s.store.QueueNotification(ctx, s.message(workspace.ID, 0, event,
		"A payment for "+name+" failed", "/billing",
		fmt.Sprintf("A payment for the %s plan of the workspace %s failed. The plan stays active while Stripe tries again. An owner can update the card on the billing page.", plan.Name, name)), now)
}

// translateMessage puts a message into the language of the person. It is stored in English, because one message goes to several people.
func translateMessage(n store.Notification) (subject, body string) {
	lang, ok := i18n.Parse(n.Language)
	if !ok || lang == i18n.English {
		return n.Subject, n.Body
	}
	lines := strings.Split(n.Body, "\n")
	for i, line := range lines {
		lines[i] = lang.Plain(line)
	}
	return lang.Plain(n.Subject), strings.Join(lines, "\n")
}

// sendMail sends the messages that are due. It stops at the first failure that can pass, because the next message would meet it too.
func (s *Server) sendMail(ctx context.Context) error {
	if s.mailer == nil {
		return nil
	}
	// When the server stops, a message that is on its way still arrives and is noted, so it is not sent again after the restart.
	stopping := ctx
	ctx = context.WithoutCancel(ctx)
	for stopping.Err() == nil {
		now := s.now()
		n, err := s.store.ClaimNotification(ctx, now, now.Add(mailLease))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		subject, body := translateMessage(n)
		sending, cancel := context.WithTimeout(ctx, mailTime)
		// Each try has the same id. When the process stops before it notes that the message was sent, mail programs can tell that the second one is the first again.
		failed := s.mailer.Send(sending, mail.Message{
			ID: fmt.Sprintf("notification-%d-%d", n.ID, n.CreatedAt.Unix()), To: n.Address, Subject: subject, Body: body,
		})
		cancel()
		if failed == nil {
			if err := s.store.EndNotification(ctx, n.ID, true, s.now()); err != nil {
				return err
			}
			continue
		}
		now = s.now()
		giveUp := errors.Is(failed, mail.ErrRefused) || now.Sub(n.CreatedAt) > sendWindow
		slog.WarnContext(ctx, "send notification failed", "notification", n.ID, "attempt", n.Attempts, "given_up", giveUp, "error", failed)
		if !giveUp {
			return s.store.RetryNotification(ctx, n.ID, retryDelay{failures: n.Attempts - 1}.after(now).until)
		}
		if err := s.store.EndNotification(ctx, n.ID, false, now); err != nil {
			return err
		}
	}
	return nil
}
