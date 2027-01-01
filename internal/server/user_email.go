package server

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"maps"
	"math"
	"net/http"
	netmail "net/mail"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/mail"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	emailCodeTTL     = 30 * time.Minute
	maxCodeAttempts  = 5
	emailCodesAtOnce = 5
	// emailCodeWait is the time between two codes for one person.
	emailCodeWait = time.Minute
)

// codeWaits has the people who just got a code. It is taken before the message leaves, so clicks at the same time send one.
type codeWaits struct {
	mu    sync.Mutex
	until map[int64]time.Time
}

func (c *codeWaits) start(user int64, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.until, func(_ int64, until time.Time) bool { return !until.After(now) })
	if _, waits := c.until[user]; waits {
		return false
	}
	if c.until == nil {
		c.until = map[int64]time.Time{}
	}
	c.until[user] = now.Add(emailCodeWait)
	return true
}

// end lets a person try again at once, because nothing was sent.
func (c *codeWaits) end(user int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.until, user)
}

// seconds is how long the person still waits, rounded up.
func (c *codeWaits) seconds(user int64, now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(0, int(math.Ceil(c.until[user].Sub(now).Seconds())))
}

// newCodeLimiter allows a few codes and then one each hour, so nobody can fill a stranger's mailbox with them.
func newCodeLimiter() *rateLimiter {
	limiter := newRateLimiter(1, emailCodesAtOnce, 16384)
	limiter.rate = 1.0 / 3600
	return limiter
}

// setEmail sends a code to an address. The address gets nothing else before the user enters the code.
func (s *Server) setEmail(ctx context.Context, user store.User, address string, lang i18n.Lang) error {
	if s.mailer == nil {
		return refuse(cloudapi.CodeNotFound, "This deployment sends no email.")
	}
	parsed, err := netmail.ParseAddress(address)
	if err != nil || parsed.Address != address || len(address) > 254 || strings.ContainsFunc(address, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return refuseField(cloudapi.CodeInvalidField, "address", "Enter an email address.")
	}
	if !s.codeWaits.start(user.ID, s.now()) {
		return refuse(cloudapi.CodeRateLimited, "A code was just sent. Wait a minute before you send another one.")
	}
	sent := false
	defer func() {
		if !sent {
			s.codeWaits.end(user.ID)
		}
	}()
	// A page that is closed or sent again meanwhile does not stop the message, or the person gets a code that does not work.
	ctx = context.WithoutCancel(ctx)
	for _, key := range []string{"user:" + apiID(user.ID), "address:" + strings.ToLower(address)} {
		if ok, _ := s.codeLimiter.allow(key); !ok {
			return refuse(cloudapi.CodeRateLimited, "Too many codes were sent. Try again in an hour.")
		}
	}
	code, brand := rand.Text()[:8], oneLine(s.cfg.Brand)
	err = s.mailer.Send(ctx, mail.Message{
		ID: "code-" + rand.Text(), To: address, Subject: lang.Plain("Confirm your email address for {brand}", brand),
		Body: lang.Plain("The GitHub account {login} wants messages from {brand} at this address. Enter this code on your account page within 30 minutes to confirm it:", user.Login, brand) + "\n\n" +
			code + "\n\n" + lang.Plain("If this was not you, ignore this message. No other message follows.") + "\n",
	})
	if err != nil {
		slog.WarnContext(ctx, "send email code failed", "user", user.ID, "error", err)
		return refuse(cloudapi.CodeMailUnsent, "The code could not be sent. Check the address and try again.")
	}
	sent = true
	// After the message, so the page never asks for a code that was not sent.
	if err := s.store.SetPendingEmail(ctx, user.ID, address, hashToken(code), s.now().Add(emailCodeTTL)); err != nil {
		return err
	}
	return s.store.SetMailLanguage(ctx, user.ID, string(lang))
}

func (s *Server) confirmEmail(ctx context.Context, user store.User, code string) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	confirmed, err := s.store.ConfirmEmail(ctx, user.ID, hashToken(code), maxCodeAttempts, s.now())
	if err == nil && !confirmed {
		return refuseField(cloudapi.CodeInvalidField, "code", "That code is wrong or too old. Send a new one if it does not work.")
	}
	return err
}

func (s *Server) handleSetEmail(w http.ResponseWriter, r *http.Request) {
	s.changeEmail(w, r, "email", func(ctx context.Context, user store.User) error {
		return s.setEmail(ctx, user, strings.TrimSpace(r.PostFormValue("address")), s.languageOf(r))
	})
}

func (s *Server) handleConfirmEmail(w http.ResponseWriter, r *http.Request) {
	s.changeEmail(w, r, "code", func(ctx context.Context, user store.User) error {
		return s.confirmEmail(ctx, user, r.PostFormValue("code"))
	})
}

func (s *Server) handleMailChoices(w http.ResponseWriter, r *http.Request) {
	s.changeEmail(w, r, "choices", func(ctx context.Context, user store.User) error {
		err := s.store.SetMailChoices(ctx, user.ID, r.PostFormValue("builds") != "", r.PostFormValue("workspace_mail") != "")
		if errors.Is(err, store.ErrNotFound) {
			return refuse(cloudapi.CodeNotFound, "You have no email address here.")
		}
		return err
	})
}

func (s *Server) handleDeleteEmail(w http.ResponseWriter, r *http.Request) {
	s.changeEmail(w, r, "delete-email", func(ctx context.Context, user store.User) error {
		return s.store.DeleteUserEmail(ctx, user.ID)
	})
}

// changeEmail runs a form about the email address on the account page.
func (s *Server) changeEmail(w http.ResponseWriter, r *http.Request, form string, change func(context.Context, store.User) error) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	if err := change(r.Context(), user); err != nil {
		if refused, ok := s.refusedForm(r, "email", form, "", err); ok {
			s.renderAccount(w, r, user, refused)
			return
		}
		s.buildFailure(w, r, "Could not save your email address.", err)
		return
	}
	http.Redirect(w, r, "/account#email", http.StatusSeeOther)
}

func (s *Server) handleCommitStatuses(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.allowCommitStatuses(r.Context(), user, workspace, r.PathValue("id"), r.PostFormValue("allowed") == "true"); err != nil {
		s.refuseOnRepositories(w, r, user, workspace, "statuses", "Could not change the repository.", err)
		return
	}
	http.Redirect(w, r, "/repositories", http.StatusSeeOther)
}
