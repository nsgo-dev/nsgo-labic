package buildrunner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/githubstub"
)

const nsgoInstalled = "v0.8.0"

// fixture is one build with stand-ins for the control plane, GitHub and nsgo.
type fixture struct {
	// source is that of the private repository acme/one, and others are private repositories by name. public ones need no token.
	source         githubstub.Source
	others, public map[string]githubstub.Source
	// allowed are the names of others that the token opens too.
	allowed []string
	secrets []Secret
	caches  string
	proxy   string
	// github sees every request to GitHub before it is answered, and answers it itself when it returns true.
	github func(w http.ResponseWriter, r *http.Request) bool
	// script runs in the stand-in for "nsgo build", with the output directory in $out.
	script string
}

const sourceToken = "source-token"

// run returns the result and the log.
func (f fixture) run(t *testing.T) (Finish, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the nsgo stand-in is a shell script")
	}
	var (
		server *httptest.Server
		result Finish
		lines  []string
		gone   atomic.Bool
	)
	git, err := githubstub.NewGit(func(token, name string) bool {
		_, public := f.public[name]
		return public || token == sourceToken && !gone.Load() && (name == "acme/one" || slices.Contains(f.allowed, name))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer git.Close()
	for _, sources := range []map[string]githubstub.Source{f.public, f.others, {"acme/one": f.source}} {
		for _, name := range slices.Sorted(maps.Keys(sources)) {
			if err := git.Add(name, sources[name]); err != nil {
				t.Fatal(err)
			}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+ClaimPath, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(Spec{Protocol: Protocol, GitHubAPI: server.URL, GitHub: server.URL, Repository: "acme/one", Repositories: f.allowed, CommitSHA: git.Head("acme/one"), AppDir: ".", Target: "linux_x64", SourceToken: sourceToken, MaxMinutes: 5, Secrets: f.secrets})
	})
	mux.HandleFunc("POST "+LogsPath, func(w http.ResponseWriter, r *http.Request) {
		var logs Logs
		json.NewDecoder(r.Body).Decode(&logs)
		lines = append(lines, logs.Lines...)
	})
	mux.HandleFunc("POST "+StartPath, func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("POST "+UploadPath, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "{}") })
	mux.HandleFunc("PUT "+ArtifactPath, func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) })
	mux.HandleFunc("POST "+CommitPath, func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("POST "+FinishPath, func(w http.ResponseWriter, r *http.Request) { json.NewDecoder(r.Body).Decode(&result) })
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		gone.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if f.github == nil || !f.github(w, r) {
			git.ServeHTTP(w, r)
		}
	})
	server = httptest.NewServer(mux)
	defer server.Close()

	// Without modules of its own, a test downloads none.
	t.Setenv("GOPROXY", cmp.Or(f.proxy, "off"))
	tools := t.TempDir()
	nsgo := filepath.Join(tools, "nsgo")
	body := "#!/bin/sh\nif [ $1 = version ]; then echo 'nsgo " + nsgoInstalled + "'; exit; fi\nout=$5\n" + f.script
	if err := os.WriteFile(nsgo, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	// "go run" prints its arguments, and the real go command does the rest.
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	goCommand := filepath.Join(tools, "go")
	body = "#!/bin/sh\nif [ $1 = run ]; then shift; echo \"go run $*\"; [ $2 = version ] || { out=$6; " + "mkdir -p \"$out/releases\"; echo deb >\"$out/releases/app.deb\"; }; exit; fi\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(goCommand, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{URL: server.URL, WorkDir: filepath.Join(t.TempDir(), "work"), Command: nsgo, Go: goCommand, Caches: f.caches, Version: "image-of-a-commit", HTTP: server.Client()}
	if err := runner.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !gone.Load() {
		t.Error("the source token is still valid")
	}
	return result, strings.Join(lines, "\n")
}

// runBuild runs a build of files that need no download.
func runBuild(t *testing.T, files map[string]string, script string) (Finish, string) {
	t.Helper()
	return fixture{source: githubstub.Source{Files: files}, script: script}.run(t)
}

const makePackage = "mkdir -p \"$out/releases\"; echo deb >\"$out/releases/app.deb\"\n"

func appFiles(goMod string) map[string]string {
	return map[string]string{"go.mod": "module example.com/app\n\ngo 1.26\n\n" + goMod, "nsgo.yaml": "name: App\n"}
}

func TestBuildUsesTheVersionOfTheApp(t *testing.T) {
	require := func(version string) string { return "require " + nsgoModule + " " + version + "\n" }
	const tool = "\ntool " + nsgoTool + "\n"
	for name, tc := range map[string]struct{ module, goMod, want, not, reason string }{
		"same version":  {goMod: require("v0.8.0"), want: "nsgo v0.8.0", not: "go run"},
		"other version": {goMod: require("v0.7.0"), want: "go run " + nsgoTool + "@v0.7.0 build -target linux_x64"},
		"other version, in the log": {goMod: require("v0.7.0"),
			want: "go.mod requires NSGo v0.7.0 and this machine has v0.8.0"},
		// nsgo itself hands over to the version in go.mod.
		"tool": {goMod: require("v0.7.0") + tool, want: "nsgo v0.8.0", not: "go run"},
		"replaced": {goMod: require("v0.7.0") + "\nreplace " + nsgoModule + " => ../nsgo\n",
			reason: `run "go get -tool ` + nsgoTool + `@v0.7.0"`},
		"replaced tool":    {goMod: require("v0.7.0") + "\nreplace " + nsgoModule + " => ../nsgo\n" + tool, want: "nsgo v0.8.0", not: "go run"},
		"NSGo itself":      {module: nsgoModule, goMod: tool, want: "go run " + nsgoTool + " build -target linux_x64", not: "nsgo v0.8.0"},
		"without a go.mod": {reason: "read the app's go.mod"},
	} {
		t.Run(name, func(t *testing.T) {
			files := appFiles(tc.goMod)
			if tc.goMod == "" {
				delete(files, "go.mod")
			}
			if tc.module != "" {
				files["go.mod"] = strings.Replace(files["go.mod"], "example.com/app", tc.module, 1)
			}
			result, log := runBuild(t, files, makePackage)
			if result.Succeeded != (tc.reason == "") || !strings.Contains(result.Reason, tc.reason) {
				t.Fatalf("result = %+v\n%s", result, log)
			}
			if !strings.Contains(log, tc.want) || tc.not != "" && strings.Contains(log, tc.not) {
				t.Fatalf("log =\n%s", log)
			}
		})
	}
}

// TestBuildLeavesNoTelemetry holds the build to a go command that starts no process beyond it.
func TestBuildLeavesNoTelemetry(t *testing.T) {
	result, log := runBuild(t, appFiles("require "+nsgoModule+" v0.8.0\n"), "echo telemetry=$(go telemetry)\n"+makePackage)
	if !result.Succeeded || !strings.Contains(log, "telemetry=off") {
		t.Fatalf("result = %+v\n%s", result, log)
	}
}

func TestShortageIsNamed(t *testing.T) {
	files := appFiles("require " + nsgoModule + " v0.8.0\n")
	result, log := runBuild(t, files, "echo 'write /tmp/x: no space left on device' >&2\nexit 1\n")
	if want := "the build machine ran out of disk space: nsgo build failed"; result.Succeeded || !strings.HasPrefix(result.Reason, want) {
		t.Fatalf("result = %+v\n%s", result, log)
	}
	if strings.Count(log, "GiB disk free") != 2 {
		t.Fatalf("the log does not show the free space at the start and the end:\n%s", log)
	}
	if runtime.GOOS == "linux" && strings.Count(log, "GiB memory free") != 2 {
		t.Fatalf("the log does not show the free memory:\n%s", log)
	}
	if result, _ := runBuild(t, files, "echo broken\nexit 1\n"); strings.Contains(result.Reason, "ran out") {
		t.Fatalf("result = %+v", result)
	}

	failed := errors.New("nsgo build failed")
	if got := nameShortage(failed, false, true).Error(); got != "the build machine ran out of memory: nsgo build failed" {
		t.Fatal(got)
	}
	if got := nameShortage(fmt.Errorf("unpack: %w", syscall.ENOSPC), false, false).Error(); !strings.HasPrefix(got, "the build machine ran out of disk space") {
		t.Fatal(got)
	}
	if nameShortage(nil, true, true) != nil {
		t.Fatal("a build that succeeded has an error")
	}
}

func TestKernelValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memory.events")
	if err := os.WriteFile(path, []byte("low 0\noom 3\noom_kill 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := kernelValue(path, "oom_kill"); got != 2 {
		t.Fatalf("oom_kill = %d", got)
	}
	if got := kernelValue(path+".missing", "oom_kill"); got != 0 {
		t.Fatalf("missing file = %d", got)
	}
}

func TestSentBytes(t *testing.T) {
	dir := t.TempDir()
	for device, sent := range map[string]string{"lo": "1000000\n", "ens4": "1200\n", "docker0": "34\n"} {
		statistics := filepath.Join(dir, device, "statistics")
		if err := os.MkdirAll(statistics, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(statistics, "tx_bytes"), []byte(sent), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := sentBytes(dir); got != 1234 {
		t.Fatalf("sent = %d", got)
	}
	if got := sentBytes(filepath.Join(dir, "missing")); got != 0 {
		t.Fatalf("sent without files = %d", got)
	}
}
