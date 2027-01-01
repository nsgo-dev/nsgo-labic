package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// tokenMargin is how long before its end a user's GitHub token is replaced,
	// so that it does not end during a request.
	tokenMargin = 5 * time.Minute
	// githubSyncTime leaves time to answer before the server's write deadline.
	githubSyncTime = 25 * time.Second
)

var (
	errGitHubAccess = errors.New("server: github did not confirm access")
	// errReauthorize means that only the user can renew the stored
	// authorization, at /auth/start.
	errReauthorize = errors.New("server: github authorization has ended")
)

func (s *Server) sealGitHubToken(token githubclient.Token) ([]byte, error) {
	plain, err := json.Marshal(token)
	if err != nil {
		return nil, err
	}
	return s.box.Seal(plain)
}

// openGitHubToken returns errReauthorize for a value that it cannot read, such
// as one sealed with an earlier key or saved before tokens were refreshed.
func (s *Server) openGitHubToken(ciphertext []byte) (githubclient.Token, error) {
	var token githubclient.Token
	plain, err := s.box.Open(ciphertext)
	if err != nil {
		return token, fmt.Errorf("%w: %w", errReauthorize, err)
	}
	if json.Unmarshal(plain, &token) != nil {
		return token, errReauthorize // The error could quote the token.
	}
	return token, nil
}

func (s *Server) tokenEnds(token githubclient.Token) bool {
	return !token.ExpiresAt.IsZero() && !token.ExpiresAt.After(s.now().Add(tokenMargin))
}

// userGitHubToken returns a token that acts for the user. It refreshes the
// stored one when that ends soon.
func (s *Server) userGitHubToken(ctx context.Context, userID int64) (string, error) {
	ciphertext, err := s.store.GitHubToken(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return "", errReauthorize
	}
	if err != nil {
		return "", err
	}
	token, err := s.openGitHubToken(ciphertext)
	if err != nil {
		return "", err
	}
	if !s.tokenEnds(token) {
		return token.Access, nil
	}

	// A refresh token works once. UpdateGitHubToken keeps two requests from
	// using it, and a request that the browser gives up must not lose the new
	// one.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	err = s.store.UpdateGitHubToken(ctx, userID, func(ciphertext []byte) ([]byte, error) {
		var err error
		if token, err = s.openGitHubToken(ciphertext); err != nil {
			return nil, err
		}
		if !s.tokenEnds(token) {
			return ciphertext, nil // Another request refreshed it.
		}
		if token.Refresh == "" {
			return nil, errReauthorize
		}
		if token, err = s.github.RefreshToken(ctx, token.Refresh); err != nil {
			return nil, fmt.Errorf("%w: %w", errGitHubAccess, err)
		}
		return s.sealGitHubToken(token)
	})
	if err != nil {
		return "", err
	}
	return token.Access, nil
}

// failGitHub answers for a request to GitHub that failed. When the user's
// authorization has ended, it asks for a new one instead of showing an error.
func (s *Server) failGitHub(w http.ResponseWriter, r *http.Request, message string, err error) {
	if needsSignIn(err) {
		slog.InfoContext(r.Context(), "github authorization has ended", "error", err)
		http.Redirect(w, r, "/auth/start", http.StatusSeeOther)
		return
	}
	slog.WarnContext(r.Context(), "github request failed", "path", r.URL.Path, "error", err)
	s.fail(w, r, http.StatusBadGateway, message)
}

// allowGitHubRedirect lets forms on this page lead to GitHub, which failGitHub
// does through /auth/start.
func (s *Server) allowGitHubRedirect(w http.ResponseWriter) {
	if u, err := url.Parse(s.github.AuthorizeURL("")); err == nil {
		allowFormRedirect(w, u.Scheme+"://"+u.Host)
	}
}

// syncInstallation saves which repositories of an installation the user sees,
// from what GitHub lists with the user's own token. A zero ownerID leaves the
// installation's owner as it is.
// syncInstallation reads the repositories of an installation that the user sees. On GitHub's page, all repositories are selected until a person changes it, so
// that is no choice of a repository to build: they wait until the person turns them on here. Actions jobs choose their machines in a workflow, so there every
// repository is on from the start.
func (s *Server) syncInstallation(ctx context.Context, userID, ownerID int64, token string, installation githubclient.Installation) error {
	repos, err := s.github.InstallationRepositories(ctx, token, installation.ID)
	if err != nil {
		return fmt.Errorf("repositories of %s: %w", installation.AccountLogin, err)
	}
	row, err := s.store.UpsertInstallation(ctx, ownerID, installation.ID, installation.AccountLogin)
	if err != nil {
		return err
	}
	rows := make([]store.Repository, 0, len(repos))
	for _, repo := range repos {
		rows = append(rows, store.Repository{GitHubID: repo.ID, FullName: repo.FullName, Private: repo.Private, DefaultBranch: repo.DefaultBranch, Waiting: installation.All && !s.cfg.JobsEnabled})
	}
	return s.store.ReplaceRepositories(ctx, userID, row.ID, rows)
}

// syncRepositories syncs all installations of the user. When GitHub does not
// answer for one, its earlier list stays, because every build asks GitHub again.
func (s *Server) syncRepositories(ctx context.Context, userID int64, token string) error {
	installations, err := s.github.Installations(ctx, token)
	if err != nil {
		return err
	}
	var failed error
	githubIDs := make([]int64, 0, len(installations))
	for _, installation := range installations {
		githubIDs = append(githubIDs, installation.ID)
		failed = errors.Join(failed, s.syncInstallation(ctx, userID, 0, token, installation))
	}
	return errors.Join(failed, s.store.KeepInstallations(ctx, userID, githubIDs))
}

// syncAtSignIn lets people in when GitHub is slow. They can refresh later.
func (s *Server) syncAtSignIn(ctx context.Context, userID int64, token string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.syncRepositories(ctx, userID, token); err != nil {
		slog.WarnContext(ctx, "sync repositories at sign-in failed", "user", userID, "error", err)
	}
}

func (s *Server) handleRefreshRepositories(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, githubSyncTime)
	defer cancel()
	token, err := s.userGitHubToken(ctx, user.ID)
	if err == nil {
		err = s.syncRepositories(ctx, user.ID, token)
	}
	if err != nil {
		s.failGitHub(w, r, "Could not read all of your repositories from GitHub. Try again.", err)
		return
	}
	if err := s.store.AddAudit(ctx, user.ID, "repositories_refreshed", ""); err != nil {
		slog.WarnContext(r.Context(), "audit refresh failed", "error", err)
	}
	http.Redirect(w, r, "/repositories", http.StatusSeeOther)
}

type accessEvent struct {
	Action       string `json:"action"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	RepositoriesRemoved []struct {
		ID int64 `json:"id"`
	} `json:"repositories_removed"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
	} `json:"repository"`
}

// handleAccessChange removes and renames repositories. It ignores added ones,
// because the event does not say who may read them: a member sees those after
// the next sync with their own token.
func (s *Server) handleAccessChange(ctx context.Context, event string, body []byte) {
	var change accessEvent
	if err := json.Unmarshal(body, &change); err != nil {
		slog.WarnContext(ctx, "ignored malformed webhook", "event", event, "error", err)
		return
	}
	var err error
	switch event + " " + change.Action {
	case "installation deleted":
		err = s.store.RemoveInstallation(ctx, change.Installation.ID)
	case "installation_repositories removed":
		removed := make([]int64, 0, len(change.RepositoriesRemoved))
		for _, repo := range change.RepositoriesRemoved {
			removed = append(removed, repo.ID)
		}
		err = s.store.RemoveRepositories(ctx, change.Installation.ID, removed)
	case "repository deleted":
		err = s.store.RemoveRepositories(ctx, change.Installation.ID, []int64{change.Repository.ID})
	case "repository renamed", "repository privatized", "repository publicized":
		if change.Repository.FullName != "" {
			err = s.store.UpdateRepository(ctx, change.Repository.ID, change.Repository.FullName, change.Repository.Private)
		}
	}
	if err != nil {
		slog.ErrorContext(ctx, "apply repository change failed", "event", event, "action", change.Action, "error", err)
	}
}
