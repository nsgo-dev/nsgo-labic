// Package githubstub is a stand-in for GitHub that serves the sources in local directories. Tests and scripts/cloud-dev.sh use it. It signs everyone in as Alice, so it must never serve a public address.
package githubstub

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// Login is who everyone signs in as.
	Login = "alice"
	// SHA is the commit of every branch and tag.
	SHA = "0123456789abcdef0123456789abcdef01234567"
	// OAuthPath is where the sign-in lives, which GitHub has on its website and not in its API.
	OAuthPath = "/login/oauth"
	// installationID is that of the app on the account that owns all repositories.
	installationID = "10"
)

// Repository is one that belongs to the organization acme.
type Repository struct {
	ID int64
	// Name is the part after "acme/".
	Name    string
	Private bool
	// Dir holds the files of its only commit.
	Dir string
}

// Server answers what the control plane and a runner ask GitHub for. A source token works until it is revoked.
type Server struct {
	http.Handler
	repositories []Repository
	mu           sync.Mutex
	live         map[string]bool
	served       int
	next         int
	fail         func(error)
}

// New returns a stand-in for the GitHub App of the control plane at app. fail gets the errors that a client sees only as a broken download.
func New(app string, repositories []Repository, fail func(error)) *Server {
	s := &Server{repositories: repositories, live: map[string]bool{}, fail: fail}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+OAuthPath+"/authorize", func(w http.ResponseWriter, r *http.Request) {
		redirect(w, r, app+"/auth/callback", url.Values{"code": {"code"}, "state": {r.URL.Query().Get("state")}})
	})
	mux.HandleFunc("POST "+OAuthPath+"/access_token", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]string{"access_token": "user-token"})
	})
	mux.HandleFunc("GET /apps/{app}/installations/new", func(w http.ResponseWriter, r *http.Request) {
		redirect(w, r, app+"/setup", url.Values{"installation_id": {installationID}, "state": {r.URL.Query().Get("state")}})
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{"id": 1, "login": Login, "name": "Alice", "created_at": "2020-01-01T00:00:00Z"})
	})
	mux.HandleFunc("GET /user/installations", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{"installations": []any{map[string]any{"id": json.Number(installationID), "account": map[string]string{"login": "acme"}}}})
	})
	mux.HandleFunc("GET /user/installations/"+installationID+"/repositories", func(w http.ResponseWriter, _ *http.Request) {
		list := []any{}
		for _, repository := range s.repositories {
			list = append(list, map[string]any{"id": repository.ID, "full_name": "acme/" + repository.Name, "private": repository.Private})
		}
		reply(w, http.StatusOK, map[string]any{"repositories": list})
	})
	mux.HandleFunc("POST /app/installations/"+installationID+"/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.next++
		token := fmt.Sprintf("source-token-%d", s.next)
		s.live[token] = true
		s.mu.Unlock()
		reply(w, http.StatusCreated, map[string]string{"token": token})
	})
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if token := bearer(r); s.live[token] {
			delete(s.live, token)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	// source answers for a repository of acme, and like GitHub it hides everything from a request without a token.
	source := func(pattern string, answer func(http.ResponseWriter, *http.Request, Repository)) {
		mux.HandleFunc("GET /repos/acme/{repo}/"+pattern, func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			live := s.live[bearer(r)]
			s.mu.Unlock()
			for _, repository := range s.repositories {
				if live && repository.Name == r.PathValue("repo") {
					answer(w, r, repository)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		})
	}
	source("commits/{ref}", func(w http.ResponseWriter, _ *http.Request, _ Repository) { io.WriteString(w, SHA) })
	source("contents/{file}", func(w http.ResponseWriter, r *http.Request, repository Repository) {
		if r.URL.Query().Get("ref") != SHA {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		http.ServeFile(w, r, filepath.Join(repository.Dir, r.PathValue("file")))
	})
	source("git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request, _ Repository) {
		io.WriteString(w, `{"ref": "refs/heads/main", "object": {"type": "commit", "sha": "`+SHA+`"}}`)
	})
	source("tarball/"+SHA, func(w http.ResponseWriter, _ *http.Request, repository Repository) {
		s.mu.Lock()
		s.served++
		s.mu.Unlock()
		if err := writeTarball(w, repository.Dir); err != nil {
			s.fail(fmt.Errorf("serve the source: %w", err))
		}
	})
	s.Handler = mux
	return s
}

// Served returns how many times a source was downloaded.
func (s *Server) Served() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.served
}

// LiveTokens returns how many source tokens were not revoked.
func (s *Server) LiveTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.live)
}

func bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func redirect(w http.ResponseWriter, r *http.Request, address string, query url.Values) {
	http.Redirect(w, r, address+"?"+query.Encode(), http.StatusFound)
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func writeTarball(w io.Writer, dir string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		header := &tar.Header{Name: "acme-app-0123456/" + filepath.ToSlash(name), Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		_, err = tw.Write(body)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}
