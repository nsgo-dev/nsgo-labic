package buildrunner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// maxSourceBytes bounds the unpacked source, against archive bombs.
const maxSourceBytes = 4 << 30

// fetchSource unpacks the commit into dir and then revokes the token, so code
// from the repository never runs while the token is valid.
func fetchSource(ctx context.Context, hc *http.Client, spec Spec, dir string) error {
	err := retry(ctx, claimTime, func() error {
		// A try that stopped leaves files.
		removeAll(dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return permanentError{err}
		}
		return download(ctx, hc, spec, dir)
	})
	if revokeErr := retry(ctx, claimTime, func() error { return revoke(ctx, hc, spec) }); err == nil {
		err = revokeErr
	}
	return err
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

func download(ctx context.Context, hc *http.Client, spec Spec, dir string) error {
	ctx, through, stop := watch(ctx)
	defer stop()
	req, err := githubRequest(ctx, http.MethodGet, spec.GitHubAPI+"/repos/"+spec.Repository+"/tarball/"+spec.CommitSHA, spec.SourceToken)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("download the source: %w", reason(ctx, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download the source: %w", answered("GitHub", resp))
	}
	body := &failing{Reader: through(resp.Body)}
	err = unpack(body, dir)
	if body.err != nil {
		return fmt.Errorf("download the source: %w", reason(ctx, body.err))
	}
	if err != nil {
		return permanentError{err}
	}
	return nil
}

// failing remembers why its reader failed, which tells a broken connection from a broken archive.
type failing struct {
	io.Reader
	err error
}

func (f *failing) Read(p []byte) (int, error) {
	n, err := f.Reader.Read(p)
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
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

// unpack extracts a GitHub tarball without its top directory. os.Root refuses
// paths and links that leave dir.
func unpack(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("read the source archive: %w", err)
	}
	defer gz.Close()
	limited := &io.LimitedReader{R: gz, N: maxSourceBytes}
	archive := tar.NewReader(limited)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if limited.N <= 0 {
			return errors.New("the source is too large")
		}
		if err != nil {
			return fmt.Errorf("read the source archive: %w", err)
		}
		_, name, ok := strings.Cut(header.Name, "/")
		name = path.Clean(name)
		if !ok || name == "." || header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name = filepath.FromSlash(name)
		if header.Typeflag != tar.TypeDir {
			if err := makeParent(root, name, 0o755); err != nil {
				return err
			}
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeSymlink:
			err = root.Symlink(header.Linkname, name)
		case tar.TypeReg:
			err = writeFile(root, name, archive, os.FileMode(header.Mode&0o777)|0o600)
		default:
			err = fmt.Errorf("unsupported entry %q in the source archive", header.Name)
		}
		if err != nil {
			return err
		}
	}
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

// checkSource stops a build whose source is not complete in GitHub's archive:
// files in Git LFS are pointers there, and submodules are empty directories.
func checkSource(dir string) error {
	modules, err := os.ReadFile(filepath.Join(dir, ".gitmodules"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if strings.Contains(string(modules), "[submodule") {
		return errors.New("the repository has Git submodules (.gitmodules), which NSGo Cloud does not download: put the files that the app needs into the repository, or use a Go module")
	}
	pointers := []string{}
	// Pointers are smaller than 1024 bytes.
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		if info, err := entry.Info(); err != nil || info.Size() >= 1024 {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && strings.HasPrefix(string(data), "version https://git-lfs.github.com/spec/v1\n") && strings.Contains(string(data), "\noid sha256:") {
			name, _ := filepath.Rel(dir, path)
			pointers = append(pointers, filepath.ToSlash(name))
		}
		return err
	})
	if err != nil || len(pointers) == 0 {
		return err
	}
	names := pointers[0]
	if more := len(pointers) - 1; more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Errorf("%s: stored in Git LFS, and GitHub's source archive holds only pointers. Turn on \"Include Git LFS objects in archives\" in the repository's settings on GitHub, or store the files in Git", names)
}

// initRepository makes the unpacked source a Git repository with its GitHub
// address as origin, without a token. nsgo reads it for install scripts and
// updates when nsgo.yaml names no repository.
func initRepository(ctx context.Context, repository, dir string, env []string) error {
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"remote", "add", "origin", "https://github.com/" + repository + ".git"},
	} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
