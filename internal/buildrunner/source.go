package buildrunner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var (
	// maxSourceBytes bounds the source together with Git's own copy of it, against repositories that unpack to much more than their size.
	maxSourceBytes int64 = 8 << 30
	// sizeInterval is the time between two looks at the size.
	sizeInterval = 5 * time.Second
)

var errSourceSize = errors.New("the source is too large: with its submodules, its files in Git LFS and Git's own copy, it may take 8 GiB")

// fetcher downloads what a build needs from repositories. It runs git, git-lfs and the go command, and none of them runs code of the repository here. The token stays in the relay.
type fetcher struct {
	relay *relay
	// env is the environment of the commands. It holds nothing of the customer's.
	env []string
}

func (f fetcher) run(ctx context.Context, dir, name string, args ...string) (string, error) {
	return f.runWith(ctx, dir, nil, name, args...)
}

// runWith returns the output of a command. Its error is that of the relay when a request failed there, and otherwise what the command said.
func (f fetcher) runWith(ctx context.Context, dir string, input io.Reader, name string, args ...string) (string, error) {
	_ = f.relay.failure()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, f.env, input, &stdout, &stderr
	killTree(cmd)
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	if ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), errSourceSize) {
			return "", permanentError{errSourceSize}
		}
		return "", permanentError{errStopped}
	}
	if failure := f.relay.failure(); failure != nil {
		return "", failure
	}
	// The address of the relay means nothing to a reader.
	text := strings.TrimSpace(strings.ReplaceAll(stderr.String(), f.relay.base, "https://github.com/"))
	const most = 2000
	if len(text) > most {
		text = "..." + strings.ToValidUTF8(text[len(text)-most:], "")
	}
	return "", permanentError{fmt.Errorf("%s: %w: %s", filepath.Base(name), err, text)}
}

// source puts the commit with its submodules and its files in Git LFS into dir.
func (f fetcher) source(ctx context.Context, spec Spec, dir string) error {
	ctx, stop := limitSize(ctx, dir)
	defer stop()
	return retry(ctx, claimTime, func() error {
		// A try that stopped leaves files.
		removeAll(dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return permanentError{err}
		}
		for _, args := range [][]string{
			// Templates can hold hooks.
			{"init", "--quiet", "--template="},
			// nsgo reads the origin for install scripts and updates when nsgo.yaml names no repository.
			{"remote", "add", "origin", "https://github.com/" + spec.Repository + ".git"},
			{"fetch", "--quiet", "--depth=1", "--no-tags", "--no-recurse-submodules", "origin", spec.CommitSHA},
			{"checkout", "--quiet", "--detach", spec.CommitSHA},
		} {
			if _, err := f.run(ctx, dir, "git", args...); err != nil {
				return fmt.Errorf("fetch the source: %w", err)
			}
		}
		if _, err := os.Lstat(filepath.Join(dir, ".gitmodules")); err == nil {
			if _, err := f.run(ctx, dir, "git", "submodule", "--quiet", "update", "--init", "--recursive", "--depth=1"); err != nil {
				return fmt.Errorf("fetch the submodules: %w", err)
			}
		}
		if err := f.largeFiles(ctx, dir); err != nil {
			return fmt.Errorf("fetch the files in Git LFS: %w", err)
		}
		if treeSize(dir) > maxSourceBytes {
			return permanentError{errSourceSize}
		}
		return nil
	})
}

// largeFiles replaces the pointers of Git LFS with the files. They come from the server of their own repository, whatever .lfsconfig says.
func (f fetcher) largeFiles(ctx context.Context, dir string) error {
	pointers, err := f.pointers(ctx, dir)
	if err != nil || len(pointers) == 0 {
		return err
	}
	if _, err := exec.LookPath("git-lfs"); err != nil {
		return permanentError{errors.New("this build machine has no git-lfs")}
	}
	for _, repository := range slices.Sorted(maps.Keys(pointers)) {
		origin, err := f.run(ctx, repository, "git", "config", "--get", "remote.origin.url")
		if err != nil {
			return err
		}
		// Git writes the files again only when they are gone. It asks the filter for those with the attribute, while "git lfs pull" would also download what only looks like a pointer.
		for _, name := range pointers[repository] {
			if err := os.Remove(filepath.Join(repository, filepath.FromSlash(name))); err != nil {
				return permanentError{err}
			}
		}
		if _, err := f.runWith(ctx, repository, strings.NewReader(strings.Join(pointers[repository], "\x00")), "git",
			// These win over .lfsconfig, which could name another server, leave files out or hide a failure.
			"-c", "lfs.url="+strings.TrimRight(strings.TrimSpace(origin), "/")+"/info/lfs", "-c", "lfs.fetchinclude=", "-c", "lfs.fetchexclude=", "-c", "lfs.skipdownloaderrors=false",
			// Every other git command here runs without this filter, so attributes of the repository start nothing.
			"-c", "filter.lfs.process=git-lfs filter-process", "-c", "filter.lfs.required=true",
			"--literal-pathspecs", "checkout", "--quiet", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return err
		}
		// Without it, git would call these files modified, and the go command writes that into the app.
		if _, err := f.run(ctx, repository, "git", "config", "filter.lfs.clean", "git-lfs clean -- %f"); err != nil {
			return err
		}
	}
	if pointers, err = f.pointers(ctx, dir); err != nil {
		return err
	}
	for repository, names := range pointers {
		name, _ := filepath.Rel(dir, filepath.Join(repository, names[0]))
		text := filepath.ToSlash(name)
		if more := len(names) - 1; more > 0 {
			text += fmt.Sprintf(" and %d more", more)
		}
		return permanentError{fmt.Errorf("%s: git-lfs left the pointer in place", text)}
	}
	return nil
}

// pointers finds the files that Git LFS keeps elsewhere, by the directory of their repository. A file that only looks like a pointer stays as it is, as in every clone.
func (f fetcher) pointers(ctx context.Context, dir string) (map[string][]string, error) {
	candidates := map[string][]string{}
	repository := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			repository[path] = repository[filepath.Dir(path)]
			if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
				repository[path] = path
			}
			return nil
		}
		// Pointers are smaller than 1024 bytes.
		if info, err := entry.Info(); err != nil || !info.Mode().IsRegular() || info.Size() >= 1024 {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && strings.HasPrefix(string(data), "version https://git-lfs.github.com/spec/v1\n") && strings.Contains(string(data), "\noid sha256:") {
			root := repository[filepath.Dir(path)]
			name, _ := filepath.Rel(root, path)
			candidates[root] = append(candidates[root], filepath.ToSlash(name))
		}
		return err
	})
	if err != nil {
		return nil, permanentError{err}
	}
	found := map[string][]string{}
	for root, names := range candidates {
		out, err := f.runWith(ctx, root, strings.NewReader(strings.Join(names, "\x00")+"\x00"), "git", "check-attr", "-z", "--stdin", "filter")
		if err != nil {
			return nil, err
		}
		// Every file has three fields: its name, "filter" and the value.
		fields := strings.Split(out, "\x00")
		for i := 0; i+2 < len(fields); i += 3 {
			if fields[i+2] == "lfs" {
				found[root] = append(found[root], fields[i])
			}
		}
	}
	return found, nil
}

// limitSize ends the context when dir grows over the limit.
func limitSize(ctx context.Context, dir string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		tick := time.NewTicker(sizeInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if treeSize(dir) > maxSourceBytes {
					cancel(errSourceSize)
				}
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// treeSize leaves out what disappears while it looks.
func treeSize(dir string) int64 {
	size := int64(0)
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				size += info.Size()
			}
		}
		return nil
	})
	return size
}

// modules downloads the Go modules of the app, so that a build without the token finds those in private repositories too. The go command unpacks modules and runs nothing of them.
func (f fetcher) modules(ctx context.Context, goCommand, appDir string) error {
	out, err := f.run(ctx, appDir, goCommand, "env", "GOWORK", "GOMOD")
	if err != nil {
		return err
	}
	workspace, file, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if workspace != "" && workspace != "off" {
		file = workspace
	}
	// Without a go.mod there is nothing to download, and the next step says so. With a vendor directory, the go command reads that.
	if file = strings.TrimSpace(file); file == "" || file == os.DevNull {
		return nil
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(file), "vendor", "modules.txt")); err == nil {
		return nil
	}
	return retry(ctx, claimTime, func() error {
		_, err := f.run(ctx, appDir, goCommand, "mod", "download")
		return err
	})
}

// privateModules is the value of GOPRIVATE. The go command tells no public proxy and no checksum database about modules in these repositories.
func privateModules(spec Spec) string {
	patterns := []string{}
	for _, name := range append([]string{spec.Repository}, spec.Repositories...) {
		patterns = append(patterns, "github.com/"+name)
		if lower := strings.ToLower(name); lower != name {
			patterns = append(patterns, "github.com/"+lower)
		}
	}
	return strings.Join(patterns, ",")
}

func githubRequest(ctx context.Context, method, url, token string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	return req, nil
}

func revoke(ctx context.Context, hc *http.Client, spec Spec) error {
	ctx, cancel := context.WithTimeout(ctx, answerTime)
	defer cancel()
	req, err := githubRequest(ctx, http.MethodDelete, spec.GitHubAPI+"/installation/token", spec.SourceToken)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("revoke the source token: %w", err)
	}
	defer resp.Body.Close()
	// GitHub does not know a token that an earlier try has revoked.
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("revoke the source token: %w", answered("GitHub", resp))
	}
	return nil
}

func makeParent(root *os.Root, name string, mode os.FileMode) error {
	if dir := filepath.Dir(name); dir != "." {
		return root.MkdirAll(dir, mode)
	}
	return nil
}

func writeFile(root *os.Root, name string, r io.Reader, mode os.FileMode) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, r); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
