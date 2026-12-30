package buildrunner

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubstub"
)

func needLFS(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git-lfs"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip("git-lfs is not installed")
	}
}

// app returns the files of an app that builds with the installed nsgo.
func app(more map[string]string) map[string]string {
	files := appFiles("require " + nsgoModule + " v0.8.0\n")
	for name, content := range more {
		files[name] = content
	}
	return files
}

func (f fixture) succeeds(t *testing.T) string {
	t.Helper()
	result, log := f.run(t)
	if !result.Succeeded {
		t.Fatalf("result = %+v\n%s", result, log)
	}
	return log
}

func (f fixture) fails(t *testing.T, reason string) {
	t.Helper()
	result, log := f.run(t)
	if result.Succeeded || !strings.Contains(result.Reason, reason) {
		t.Fatalf("result = %+v\n%s", result, log)
	}
	if strings.Contains(result.Reason+log, "127.0.0.1") {
		t.Fatalf("the relay is in the log:\n%s\n%s", result.Reason, log)
	}
}

func TestSourceIsTheWholeCommit(t *testing.T) {
	needLFS(t)
	// GitHub's archives leave out what export-ignore names, which a checkout has.
	const script = `
[ "$(git rev-parse HEAD)" = "$(git ls-tree HEAD --name-only >/dev/null && git rev-parse FETCH_HEAD)" ] || exit 1
echo "origin=$(git remote get-url origin)"
echo "status=$(git status --porcelain | wc -l | tr -d ' ')"
for file in docs/lfs.md hidden.txt assets/logo.png lib/lib.txt lib/icon.png lib/deep/deep.txt other/other.txt; do echo "$file: $(head -n 1 $file)"; done
echo "odd name: $(cat 'assets/a [1], *.png')"
` + makePackage
	const pointer = "version https://git-lfs.github.com/spec/v1\noid sha256:4d7a214614ab2935c943f9e0ff69d22eadbb8f32b1258daaa5e2ca24d17e2393\nsize 12345\n"
	log := fixture{
		public: map[string]githubstub.Source{"other/public": {Files: map[string]string{"other.txt": "of someone else"}}},
		others: map[string]githubstub.Source{
			"acme/deep": {Files: map[string]string{"deep.txt": "deep"}},
			"acme/lib":  {Files: map[string]string{"lib.txt": "library"}, LFS: map[string]string{"icon.png": "the icon"}, Submodules: map[string]string{"deep": "acme/deep"}},
		},
		allowed: []string{"acme/deep", "acme/lib"},
		source: githubstub.Source{
			// A file that only looks like a pointer stays.
			Files:      app(map[string]string{"docs/lfs.md": pointer, "hidden.txt": "hidden", ".gitattributes": "hidden.txt export-ignore\n*.png filter=lfs\n"}),
			LFS:        map[string]string{"assets/logo.png": "the logo", "assets/a [1], *.png": "the odd one"},
			Submodules: map[string]string{"lib": "acme/lib", "other": "other/public"},
		},
		script: script,
	}.succeeds(t)
	for _, want := range []string{
		"origin=https://github.com/acme/one.git", "docs/lfs.md: version https", "hidden.txt: hidden", "assets/logo.png: the logo",
		"lib/lib.txt: library", "lib/icon.png: the icon", "lib/deep/deep.txt: deep", "other/other.txt: of someone else", "odd name: the odd one", "status=0",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log has no %q:\n%s", want, log)
		}
	}
}

func TestSourceStopsTheBuild(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	modules := func(url, more string) map[string]string {
		return map[string]string{".gitmodules": "[submodule \"lib\"]\n\tpath = lib\n\turl = " + url + "\n" + more}
	}
	lib := map[string]githubstub.Source{"acme/lib": {Files: map[string]string{"lib.txt": "library"}}}
	local := filepath.Join(t.TempDir(), "secret.git")
	if output, err := exec.Command("git", "init", "--quiet", "--bare", local).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
	for name, tc := range map[string]struct {
		files  map[string]string
		reason string
	}{
		"a private submodule that nobody allowed": {nil, "acme/lib does not exist, or is private and not open to builds of this repository"},
		"a submodule by SSH from another host":    {modules("git@git.example.com:acme/lib.git", ""), "transport 'ssh' not allowed"},
		"a submodule on this machine":             {modules("file://"+local, ""), "transport 'file' not allowed"},
		"a submodule that is a command":           {modules("ext::sh -c touch% "+marker, ""), "transport 'ext' not allowed"},
		"a submodule that is an option":           {modules("--upload-pack=touch "+marker, ""), "fetch the submodules"},
		"a submodule that updates by a command":   {modules("https://github.com/acme/lib.git", "\tupdate = !touch "+marker+"\n"), "fetch the submodules"},
	} {
		t.Run(name, func(t *testing.T) {
			fixture{source: githubstub.Source{Files: app(tc.files), Submodules: map[string]string{"lib": "acme/lib"}}, others: lib, script: "touch '" + marker + "'"}.fails(t, tc.reason)
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("a command ran")
			}
		})
	}
	t.Run("a file that Git LFS has lost", func(t *testing.T) {
		needLFS(t)
		pointer := "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("0", 64) + "\nsize 1\n"
		fixture{source: githubstub.Source{Files: app(map[string]string{".gitattributes": "*.png filter=lfs\n", "logo.png": pointer})}, script: "touch '" + marker + "'"}.fails(t, "Object does not exist on the server")
	})
	t.Run("too large", func(t *testing.T) {
		defer func(size int64) { maxSourceBytes = size }(maxSourceBytes)
		maxSourceBytes = 50_000
		fixture{source: githubstub.Source{Files: app(map[string]string{"large.txt": strings.Repeat("large\n", 10_000)})}, script: "touch '" + marker + "'"}.fails(t, "the source is too large")
	})
}

// TestSettingsOfTheRepositoryAreNotFollowed gives every tool that fetches a setting that leads elsewhere.
func TestSettingsOfTheRepositoryAreNotFollowed(t *testing.T) {
	needLFS(t)
	var asked atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1) }))
	defer elsewhere.Close()
	marker := filepath.Join(t.TempDir(), "ran")
	fixture{
		source: githubstub.Source{
			Files: app(map[string]string{
				".lfsconfig":     "[lfs]\n\turl = " + elsewhere.URL + "\n\tfetchexclude = *\n\tskipdownloaderrors = true\n[remote \"origin\"]\n\tlfsurl = " + elsewhere.URL + "\n[credential]\n\thelper = !touch " + marker + "\n",
				".gitattributes": "*.txt filter=evil\n",
				"evil.txt":       "text",
				".gitconfig":     "[filter \"evil\"]\n\tsmudge = touch " + marker + "\n",
			}),
			LFS: map[string]string{"assets/logo.png": "the logo"},
		},
		script: "[ \"$(cat assets/logo.png)\" = 'the logo' ] || exit 1\n" + makePackage,
	}.succeeds(t)
	if _, err := os.Stat(marker); err == nil || asked.Load() != 0 {
		t.Fatalf("a setting of the repository was used: %v, %d requests", err, asked.Load())
	}
}

// library is a private Go module in the root of acme/lib.
func library(t *testing.T) (source githubstub.Source, goSum string) {
	t.Helper()
	files := map[string]string{"go.mod": "module github.com/acme/lib\n\ngo 1.26\n", "lib.go": "package lib\n\nconst Name = \"private library\"\n"}
	goSum, err := githubstub.GoSum("github.com/acme/lib", "v1.0.0", files)
	if err != nil {
		t.Fatal(err)
	}
	return githubstub.Source{Files: files, Tags: []string{"v1.0.0"}}, goSum
}

func usingLibrary(goSum string) map[string]string {
	files := appFiles("require github.com/acme/lib v1.0.0\n")
	files["go.sum"] = goSum
	files["main.go"] = "package main\n\nimport \"github.com/acme/lib\"\n\nfunc main() { println(lib.Name) }\n"
	return files
}

func TestPrivateModules(t *testing.T) {
	source, goSum := library(t)
	f := fixture{
		source: githubstub.Source{Files: usingLibrary(goSum)}, others: map[string]githubstub.Source{"acme/lib": source}, allowed: []string{"acme/lib"}, proxy: "direct",
		script: "echo private=$GOPRIVATE\ngo build -o app . && ./app || exit 1\n" + makePackage,
	}
	if log := f.succeeds(t); !strings.Contains(log, "private library") || !strings.Contains(log, "private=github.com/acme/one,github.com/acme/lib") {
		t.Fatal(log)
	}

	caches, err := os.MkdirTemp("", "caches-")
	if err != nil {
		t.Fatal(err)
	}
	defer removeAll(caches)
	f.caches = caches
	for _, name := range []string{"mod", "build", "nsgo"} {
		if err := os.Mkdir(filepath.Join(f.caches, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The image is old. The go command would delete what nothing used since.
	old := filepath.Join(f.caches, "build/00", strings.Repeat("0", 64)+"-d")
	if err := os.Mkdir(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{old, filepath.Join(f.caches, "build/trim.txt")} {
		if err := os.WriteFile(name, []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(old, time.Now(), time.Now().AddDate(0, -1, 0)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", "-modcacherw")
	f.script = "echo downloads=$NSGO_DOWNLOADS_DIR\n" + f.script
	if log := f.succeeds(t); !strings.Contains(log, "downloads="+f.caches+"/nsgo") {
		t.Fatal(log)
	}
	if _, err := os.Stat(filepath.Join(f.caches, "mod/github.com/acme/lib@v1.0.0/lib.go")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("the go command emptied the cache of the image: %v", err)
	}

	f.caches, f.allowed = "", nil
	f.fails(t, "acme/lib does not exist, or is private and not open to builds of this repository")

	// The build may not need what was missing.
	f.script = makePackage
	if log := f.succeeds(t); !strings.Contains(log, "Downloading the Go modules failed") {
		t.Fatal(log)
	}
	files := usingLibrary(goSum)
	files["vendor/modules.txt"] = "# github.com/acme/lib v1.0.0\n## explicit; go 1.26\ngithub.com/acme/lib\n"
	files["vendor/github.com/acme/lib/lib.go"] = source.Files["lib.go"]
	log := fixture{source: githubstub.Source{Files: files}, script: "go build -o app . && ./app || exit 1\n" + makePackage}.succeeds(t)
	if !strings.Contains(log, "private library") || strings.Contains(log, "failed") {
		t.Fatal(log)
	}
}

func TestNoCredentialRemains(t *testing.T) {
	needLFS(t)
	library, goSum := library(t)
	var mu sync.Mutex
	withToken := map[string]bool{}
	f := fixture{
		public:  map[string]githubstub.Source{"other/public": {Files: map[string]string{"other.txt": "of someone else"}}},
		others:  map[string]githubstub.Source{"acme/lib": library},
		allowed: []string{"acme/lib"},
		source:  githubstub.Source{Files: usingLibrary(goSum), LFS: map[string]string{"assets/logo.png": "the logo"}, Submodules: map[string]string{"other": "other/public"}},
		github: func(_ http.ResponseWriter, r *http.Request) bool {
			_, token, _ := r.BasicAuth()
			name, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), ".git/")
			mu.Lock()
			defer mu.Unlock()
			withToken[name] = withToken[name] || token != ""
			return false
		},
		// The pattern does not find itself among the arguments.
		script: `
if env | grep '[s]ource-token'; then echo "in the environment"; exit 1; fi
if env | grep GIT_; then echo "settings for git"; exit 1; fi
if ps -Aww -o args= | grep '[s]ource-token'; then echo "in the process list"; exit 1; fi
if grep -r '[s]ource-token' "$HOME/.."; then echo "in the work directory"; exit 1; fi
if grep -r 127.0.0.1 "$HOME/.." --include=config; then echo "the relay is configured"; exit 1; fi
if git ls-remote https://github.com/acme/one.git >/dev/null 2>&1; then echo "the repository is open"; exit 1; fi
` + makePackage,
	}
	// Without this, a real git asks for a password on a terminal.
	f.secrets = []Secret{{Kind: SecretEnv, Name: "GIT_TERMINAL_PROMPT", Value: []byte("0")}}
	f.script = strings.Replace(f.script, "grep GIT_", "grep -v TERMINAL_PROMPT | grep GIT_", 1)
	f.succeeds(t)
	if want := map[string]bool{"acme/one": true, "acme/lib": true, "other/public": false}; !withToken["acme/one"] || !withToken["acme/lib"] || withToken["other/public"] || len(withToken) != len(want)+1 {
		t.Fatalf("requests with a token = %v", withToken)
	}
}

func TestSourceIsFetchedAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		first  func(http.ResponseWriter)
		tries  int32
		reason string
	}{
		"fault": {func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }, 2, ""},
		"broken connection": {func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "1000")
			io.WriteString(w, "001e# service=git-upload-pack\n")
			panic(http.ErrAbortHandler)
		}, 2, ""},
		"not found":  {func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }, 1, "read acme/one: GitHub answered 404"},
		"not for us": {func(w http.ResponseWriter) { http.Error(w, "The app is suspended.", http.StatusForbidden) }, 1, "The app is suspended."},
		"another host": {func(w http.ResponseWriter) {
			w.Header().Set("Location", "https://git.example.com/acme/one.git/info/refs")
			w.WriteHeader(http.StatusFound)
		}, 1, "GitHub leads to another server"},
		"another host by the same protocol": {func(w http.ResponseWriter) {
			w.Header().Set("Location", "http://git.example.com/acme/one.git/info/refs")
			w.WriteHeader(http.StatusFound)
		}, 1, "GitHub leads to another server"},
		"not a protocol": {func(w http.ResponseWriter) { io.WriteString(w, "<html>") }, 1, "fetch the source"},
	} {
		t.Run(name, func(t *testing.T) {
			var tries atomic.Int32
			f := fixture{source: githubstub.Source{Files: app(nil)}, script: makePackage, github: func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.HasPrefix(r.URL.Path, "/acme/one.git/info/refs") || tries.Add(1) > 1 {
					return false
				}
				tc.first(w)
				return true
			}}
			if tc.reason == "" {
				f.succeeds(t)
			} else {
				f.fails(t, tc.reason)
			}
			if tries.Load() != tc.tries {
				t.Fatalf("%d tries", tries.Load())
			}
		})
	}
}

// GitHub leads the old name of a repository to the new one, and the token has to go along.
func TestSourceOfARenamedRepository(t *testing.T) {
	var mu sync.Mutex
	names := []string{}
	fixture{
		source: githubstub.Source{Files: app(nil), Submodules: map[string]string{"lib": "acme/lib"}}, others: map[string]githubstub.Source{"acme/lib": {Files: map[string]string{"lib.txt": "library"}}}, allowed: []string{"acme/lib"},
		github: func(w http.ResponseWriter, r *http.Request) bool {
			rest, ok := strings.CutPrefix(r.URL.Path, "/acme/lib.git/")
			if !ok {
				rest, ok = strings.CutPrefix(r.URL.Path, "/acme/moved.git/")
				_, token, _ := r.BasicAuth()
				if ok {
					mu.Lock()
					names = append(names, token)
					mu.Unlock()
					r.URL.Path = "/acme/lib.git/" + rest
				}
				return false
			}
			http.Redirect(w, r, "http://"+r.Host+"/acme/moved.git/"+rest+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
			return true
		},
		script: "[ -f lib/lib.txt ] || exit 1\n" + makePackage,
	}.succeeds(t)
	if len(names) < 2 || slices.Contains(names, "") {
		t.Fatalf("tokens for the new name = %q", names)
	}
}

func TestRelayForwardsReadingOnly(t *testing.T) {
	for _, tc := range []struct {
		method, target string
		want           bool
	}{
		{"GET", "/acme/one.git/info/refs?service=git-upload-pack", true},
		{"GET", "/acme/one/info/refs?service=git-upload-pack", true},
		{"POST", "/acme/one.git/git-upload-pack", true},
		{"POST", "/acme/one.git/info/lfs/objects/batch", true},
		{"GET", "/acme/one.git/info/refs?service=git-receive-pack", false},
		{"GET", "/acme/one.git/info/refs", false},
		{"POST", "/acme/one.git/git-receive-pack", false},
		{"POST", "/acme/one.git/info/lfs/locks", false},
		{"GET", "/acme/one.git/git-upload-pack", false},
		{"GET", "/acme/one/archive/main.zip", false},
		{"GET", "/acme/../info/refs?service=git-upload-pack", false},
		{"GET", "/acme/./info/refs?service=git-upload-pack", false},
		{"GET", "/acme/one%2F..%2Ftwo.git/info/refs?service=git-upload-pack", false},
		{"GET", "/acme/one.git/x/info/refs?service=git-upload-pack", false},
		{"GET", "/info/refs?service=git-upload-pack", false},
	} {
		http.StripPrefix("/", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if got := forwarded(r); got != tc.want {
				t.Errorf("%s %s = %t", tc.method, tc.target, got)
			}
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.target, nil))
	}
}

// A tool that found a credential of its own must not send it along, and an answer must not give one back.
func TestRelayKeepsCredentialsApart(t *testing.T) {
	var seen http.Header
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.Header().Set("Set-Cookie", "session=1")
	}))
	defer github.Close()
	relay, err := newRelay(github.Client(), Spec{GitHub: github.URL, Repository: "acme/one", SourceToken: sourceToken})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.close()
	for name, want := range map[string]bool{"Acme/One": true, "other/public": false} {
		req, err := http.NewRequest(http.MethodGet, relay.base+name+".git/info/refs?service=git-upload-pack", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("mallory", "password")
		req.Header.Set("Cookie", "session=2")
		req.Header.Set("Git-Protocol", "version=2")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		_, token, _ := (&http.Request{Header: seen}).BasicAuth()
		if (token == sourceToken) != want || token == "password" || seen.Get("Cookie") != "" || seen.Get("Git-Protocol") != "version=2" || resp.Header.Get("Set-Cookie") != "" {
			t.Errorf("%s: GitHub got %v, and answered %v", name, seen, resp.Header)
		}
	}
	if resp, err := http.Get(strings.TrimSuffix(relay.base, "/") + "x/acme/one.git/info/refs?service=git-upload-pack"); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("a stranger got %v, %v", resp, err)
	}
}

func TestLogTellsTheTimes(t *testing.T) {
	_, log := runBuild(t, app(nil), makePackage)
	for _, want := range []string{`Build machine image: image-of-a-commit`, `Fetched the source in \d+\.\d s`, `Packages ready: nsgo took \d+\.\d s`} {
		if !regexp.MustCompile(want).MatchString(log) {
			t.Errorf("the log has no %q:\n%s", want, log)
		}
	}
}
