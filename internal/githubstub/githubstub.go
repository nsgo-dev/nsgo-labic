// Package githubstub is a stand-in for GitHub that serves repositories made of local files. Tests and scripts/cloud-dev.sh use it. It signs everyone in as Alice, so it must never serve a public address.
package githubstub

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
)

const (
	// Login is who everyone signs in as.
	Login = "alice"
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
	Source
}

// Server answers what the control plane and a runner ask GitHub for. A source token works until it is revoked.
type Server struct {
	http.Handler
	repositories []Repository
	git          *Git
	mu           sync.Mutex
	// live holds the repositories that a token opens, by its text.
	live map[string][]int64
	next int
}

// New returns a stand-in for the GitHub App of the control plane at app. A repository comes after its submodules.
func New(app string, repositories []Repository) (*Server, error) {
	s := &Server{repositories: repositories, live: map[string][]int64{}}
	git, err := NewGit(s.opens)
	if err != nil {
		return nil, err
	}
	s.git = git
	for _, repository := range repositories {
		if err := git.Add("acme/"+repository.Name, repository.Source); err != nil {
			git.Close()
			return nil, err
		}
	}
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
	mux.HandleFunc("POST /app/installations/"+installationID+"/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			RepositoryIDs []int64 `json:"repository_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil && err != io.EOF {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(request.RepositoryIDs) == 0 {
			for _, repository := range repositories {
				request.RepositoryIDs = append(request.RepositoryIDs, repository.ID)
			}
		}
		s.mu.Lock()
		s.next++
		token := fmt.Sprintf("source-token-%d", s.next)
		s.live[token] = request.RepositoryIDs
		s.mu.Unlock()
		reply(w, http.StatusCreated, map[string]string{"token": token})
	})
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if token := bearer(r); s.live[token] != nil {
			delete(s.live, token)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	// source answers for a repository of acme, and like GitHub it hides everything from a request without a token.
	source := func(pattern string, answer func(http.ResponseWriter, *http.Request, Repository)) {
		mux.HandleFunc("GET /repos/acme/{repo}/"+pattern, func(w http.ResponseWriter, r *http.Request) {
			for _, repository := range s.repositories {
				if token := bearer(r); token != "" && repository.Name == r.PathValue("repo") && s.opens(token, "acme/"+repository.Name) {
					answer(w, r, repository)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		})
	}
	source("commits/{ref}", func(w http.ResponseWriter, r *http.Request, repository Repository) {
		head, ref := git.Head("acme/"+repository.Name), r.PathValue("ref")
		if ref != head && ref != "main" && !slices.Contains(repository.Tags, ref) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		io.WriteString(w, head)
	})
	source("contents/{file...}", func(w http.ResponseWriter, r *http.Request, repository Repository) {
		content, err := git.file("acme/"+repository.Name, r.PathValue("file"))
		if err != nil || r.URL.Query().Get("ref") != git.Head("acme/"+repository.Name) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write(content)
	})
	source("git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request, repository Repository) {
		io.WriteString(w, `{"ref": "refs/heads/main", "object": {"type": "commit", "sha": "`+git.Head("acme/"+repository.Name)+`"}}`)
	})
	source("collaborators/{login}/permission", func(w http.ResponseWriter, r *http.Request, _ Repository) {
		if r.PathValue("login") != Login {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reply(w, http.StatusOK, map[string]any{"permission": "admin", "user": map[string]any{"id": 1, "login": Login}})
	})
	mux.Handle("/acme/", git)
	mux.Handle("/lfs-objects/", git)
	s.Handler = mux
	return s, nil
}

// Close deletes the commits.
func (s *Server) Close() error { return s.git.Close() }

// opens lets everybody read a public repository, and a live token those it is for.
func (s *Server) opens(token, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.repositories, func(repository Repository) bool {
		return "acme/"+repository.Name == name && (!repository.Private || slices.Contains(s.live[token], repository.ID))
	})
}

// Served returns how many times the repository acme/name was fetched.
func (s *Server) Served(name string) int { return s.git.Served("acme/" + name) }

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
