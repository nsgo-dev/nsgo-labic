package buildrunner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

const nsgoInstalled = "v0.8.0"

// runBuild runs one build of the files with stand-ins for the control plane,
// GitHub and nsgo. The stand-in for nsgo runs script for "nsgo build", with the
// output directory in $out. It returns the result and the log.
func runBuild(t *testing.T, files map[string]string, script string) (Finish, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the nsgo stand-in is a shell script")
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "top/" + name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()

	var (
		server *httptest.Server
		result Finish
		lines  []string
	)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+ClaimPath, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(Spec{Protocol: Protocol, GitHubAPI: server.URL, Repository: "acme/one", CommitSHA: "sha", AppDir: ".", Target: "linux_x64", SourceToken: "source-token", MaxMinutes: 5})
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
	mux.HandleFunc("GET /repos/acme/one/tarball/sha", func(w http.ResponseWriter, r *http.Request) { w.Write(archive.Bytes()) })
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	server = httptest.NewServer(mux)
	defer server.Close()

	tools := t.TempDir()
	nsgo := filepath.Join(tools, "nsgo")
	body := "#!/bin/sh\nif [ $1 = version ]; then echo 'nsgo " + nsgoInstalled + "'; exit; fi\nout=$5\n" + script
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
	runner := &Runner{URL: server.URL, WorkDir: filepath.Join(t.TempDir(), "work"), Command: nsgo, Go: goCommand, HTTP: server.Client()}
	if err := runner.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	return result, strings.Join(lines, "\n")
}

const makePackage = "mkdir -p \"$out/releases\"; echo deb >\"$out/releases/app.deb\"\n"

func appFiles(goMod string) map[string]string {
	return map[string]string{"go.mod": "module example.com/app\n\ngo 1.26\n\n" + goMod, "nsgo.yaml": "name: App\n"}
}

func TestBuildUsesTheVersionOfTheApp(t *testing.T) {
	require := func(version string) string { return "require " + nsgoModule + " " + version + "\n" }
	const tool = "\ntool " + nsgoTool + "\n"
	for name, tc := range map[string]struct{ goMod, want, not, reason string }{
		"same version":  {goMod: require("v0.8.0"), want: "nsgo v0.8.0", not: "go run"},
		"other version": {goMod: require("v0.7.0"), want: "go run " + nsgoTool + "@v0.7.0 build -target linux_x64"},
		"other version, in the log": {goMod: require("v0.7.0"),
			want: "go.mod requires NSGo v0.7.0 and this machine has v0.8.0"},
		// nsgo itself hands over to the version in go.mod.
		"tool": {goMod: require("v0.7.0") + tool, want: "nsgo v0.8.0", not: "go run"},
		"replaced": {goMod: require("v0.7.0") + "\nreplace " + nsgoModule + " => ../nsgo\n",
			reason: `run "go get -tool ` + nsgoTool + `@v0.7.0"`},
		"replaced tool":    {goMod: require("v0.7.0") + "\nreplace " + nsgoModule + " => ../nsgo\n" + tool, want: "nsgo v0.8.0", not: "go run"},
		"without a go.mod": {reason: "read the app's go.mod"},
	} {
		t.Run(name, func(t *testing.T) {
			files := appFiles(tc.goMod)
			if tc.goMod == "" {
				delete(files, "go.mod")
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

func TestSourceHasAnOriginWithoutToken(t *testing.T) {
	files := appFiles("require " + nsgoModule + " v0.8.0\n")
	result, log := runBuild(t, files, "echo origin=$(git remote get-url origin); grep -r source-token . && exit 1\n"+makePackage)
	if !result.Succeeded || !strings.Contains(log, "origin=https://github.com/acme/one.git") {
		t.Fatalf("result = %+v\n%s", result, log)
	}
}

func TestIncompleteSourceStopsTheBuild(t *testing.T) {
	const pointer = "version https://git-lfs.github.com/spec/v1\noid sha256:4d7a214614ab2935c943f9e0ff69d22eadbb8f32b1258daaa5e2ca24d17e2393\nsize 12345\n"
	for name, tc := range map[string]struct {
		files  map[string]string
		reason string
	}{
		"one pointer":  {map[string]string{"assets/logo.png": pointer}, "assets/logo.png: stored in Git LFS"},
		"two pointers": {map[string]string{"assets/a.png": pointer, "assets/b.png": pointer}, "assets/a.png and 1 more: stored in Git LFS"},
		"submodule":    {map[string]string{".gitmodules": "[submodule \"lib\"]\n\tpath = lib\n\turl = https://github.com/acme/lib\n"}, "Git submodules"},
		// A file about Git LFS, and what stays after the last submodule was removed.
		"neither": {map[string]string{"docs/lfs.md": "Pointers start with:\n" + pointer, ".gitmodules": "\n"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			files := appFiles("require " + nsgoModule + " v0.8.0\n")
			for path, body := range tc.files {
				files[path] = body
			}
			result, log := runBuild(t, files, makePackage)
			if result.Succeeded != (tc.reason == "") || !strings.Contains(result.Reason, tc.reason) {
				t.Fatalf("result = %+v\n%s", result, log)
			}
			if tc.reason != "" && strings.Contains(log, "Running nsgo") {
				t.Fatalf("nsgo ran:\n%s", log)
			}
		})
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
