package githubstub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Source is what a repository holds in its only commit, which is also that of its tags.
type Source struct {
	// Dir holds files, and Files adds more by their path.
	Dir   string
	Files map[string]string
	// LFS holds files that the commit only points to.
	LFS map[string]string
	// Submodules are the names of repositories by their path. Without a .gitmodules in Files, they get one that names them on github.com.
	Submodules map[string]string
	Tags       []string
}

// Git serves repositories as GitHub does, over Git's own protocol and that of Git LFS.
type Git struct {
	dir     string
	command string
	// opens reports whether a token reads the repository. The token is empty for a request without one.
	opens func(token, name string) bool

	mu      sync.Mutex
	heads   map[string]string
	objects map[string][]byte
	served  map[string]int
}

func NewGit(opens func(token, name string) bool) (*Git, error) {
	path, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		return nil, fmt.Errorf("find git: %w", err)
	}
	dir, err := os.MkdirTemp("", "github-stub-")
	if err != nil {
		return nil, err
	}
	return &Git{dir: dir, command: filepath.Join(strings.TrimSpace(string(path)), "git-http-backend"), opens: opens, heads: map[string]string{}, objects: map[string][]byte{}, served: map[string]int{}}, nil
}

func (g *Git) Close() error { return os.RemoveAll(g.dir) }

// Add commits a source as the repository name, which is that of an owner with that of the repository.
func (g *Git) Add(name string, source Source) error {
	bare := filepath.Join(g.dir, name+".git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		return err
	}
	git := func(input string, args ...string) (string, error) {
		cmd := exec.CommandContext(context.Background(), "git", append([]string{"--git-dir=" + bare}, args...)...)
		cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_AUTHOR_NAME=Alice", "GIT_AUTHOR_EMAIL=alice@example.com", "GIT_COMMITTER_NAME=Alice", "GIT_COMMITTER_EMAIL=alice@example.com")
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := git("", "init", "--quiet", "--bare", "--initial-branch=main", "--template="); err != nil {
		return err
	}
	for _, setting := range []string{"uploadpack.allowAnySHA1InWant=true", "core.autocrlf=false"} {
		key, value, _ := strings.Cut(setting, "=")
		if _, err := git("", "config", key, value); err != nil {
			return err
		}
	}
	if source.Dir != "" {
		if _, err := git("", "--work-tree="+source.Dir, "add", "--all", "--force", "."); err != nil {
			return err
		}
	}
	files := maps.Clone(source.Files)
	if files == nil {
		files = map[string]string{}
	}
	attributes, modules := "", ""
	for _, path := range slices.Sorted(maps.Keys(source.LFS)) {
		content := source.LFS[path]
		sum := sha256.Sum256([]byte(content))
		id := hex.EncodeToString(sum[:])
		files[path] = fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", id, len(content))
		attributes += path + " filter=lfs diff=lfs merge=lfs -text\n"
		g.mu.Lock()
		g.objects[id] = []byte(content)
		g.mu.Unlock()
	}
	if attributes != "" {
		files[".gitattributes"] += attributes
	}
	links := map[string]string{}
	for _, path := range slices.Sorted(maps.Keys(source.Submodules)) {
		module := source.Submodules[path]
		if links[path] = g.Head(module); links[path] == "" {
			return fmt.Errorf("%s has the submodule %s, which was not added before", name, module)
		}
		modules += fmt.Sprintf("[submodule %q]\n\tpath = %s\n\turl = https://github.com/%s.git\n", path, path, module)
	}
	if _, ok := files[".gitmodules"]; !ok && modules != "" {
		files[".gitmodules"] = modules
	}
	for path, content := range files {
		id, err := git(content, "hash-object", "-w", "--stdin")
		if err == nil {
			_, err = git("", "update-index", "--add", "--cacheinfo", "100644,"+id+","+path)
		}
		if err != nil {
			return err
		}
	}
	for path, commit := range links {
		if _, err := git("", "update-index", "--add", "--cacheinfo", "160000,"+commit+","+path); err != nil {
			return err
		}
	}
	tree, err := git("", "write-tree")
	if err != nil {
		return err
	}
	head, err := git("", "commit-tree", "-m", "commit", tree)
	if err != nil {
		return err
	}
	refs := []string{"refs/heads/main"}
	for _, tag := range source.Tags {
		refs = append(refs, "refs/tags/"+tag)
	}
	for _, ref := range refs {
		if _, err := git("", "update-ref", ref, head); err != nil {
			return err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.heads[name] = head
	return nil
}

// Head returns the commit of a repository, or an empty string without one.
func (g *Git) Head(name string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.heads[name]
}

// Served returns how many times a repository was fetched.
func (g *Git) Served(name string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.served[name]
}

func (g *Git) file(name, path string) ([]byte, error) {
	return exec.Command("git", "--git-dir="+filepath.Join(g.dir, name+".git"), "cat-file", "blob", "refs/heads/main:"+path).Output()
}

// ServeHTTP answers for /OWNER/REPO.git and, without a token, for the files that Git LFS was told the addresses of.
func (g *Git) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if id, ok := strings.CutPrefix(r.URL.Path, "/lfs-objects/"); ok {
		g.mu.Lock()
		content, ok := g.objects[id]
		g.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "this server takes signed addresses only", http.StatusBadRequest)
			return
		}
		w.Write(content)
		return
	}
	name, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), ".git/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, token, _ := r.BasicAuth()
	if g.Head(name) == "" || !g.opens(token, name) {
		if token == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "Repository not found.", http.StatusUnauthorized)
			return
		}
		http.Error(w, "Repository not found.", http.StatusNotFound)
		return
	}
	if rest == "info/lfs/objects/batch" {
		g.batch(w, r)
		return
	}
	if rest == "info/refs" {
		g.mu.Lock()
		g.served[name]++
		g.mu.Unlock()
	}
	(&cgi.Handler{Path: g.command, Env: []string{"GIT_PROJECT_ROOT=" + g.dir, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_PROTOCOL=" + r.Header.Get("Git-Protocol")}}).ServeHTTP(w, r)
}

// batch tells where the files of Git LFS are.
func (g *Git) batch(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Objects []struct {
			OID  string `json:"oid"`
			Size int64  `json:"size"`
		} `json:"objects"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	objects := []any{}
	for _, object := range request.Objects {
		g.mu.Lock()
		_, ok := g.objects[object.OID]
		g.mu.Unlock()
		if !ok {
			objects = append(objects, map[string]any{"oid": object.OID, "size": object.Size, "error": map[string]any{"code": http.StatusNotFound, "message": "Object does not exist on the server"}})
			continue
		}
		objects = append(objects, map[string]any{"oid": object.OID, "size": object.Size, "actions": map[string]any{
			"download": map[string]any{"href": "http://" + r.Host + "/lfs-objects/" + object.OID},
		}})
	}
	w.Header().Set("Content-Type", "application/vnd.git-lfs+json")
	json.NewEncoder(w).Encode(map[string]any{"transfer": "basic", "objects": objects})
}
