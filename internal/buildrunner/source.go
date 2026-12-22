package buildrunner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// maxSourceBytes bounds the unpacked source, against archive bombs.
const maxSourceBytes = 4 << 30

// fetchSource unpacks the commit into dir and then revokes the token, so code
// from the repository never runs while the token is valid.
func fetchSource(ctx context.Context, hc *http.Client, spec Spec, dir string) error {
	err := download(ctx, hc, spec, dir)
	if revokeErr := revoke(ctx, hc, spec); err == nil {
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
	req, err := githubRequest(ctx, http.MethodGet, spec.GitHubAPI+"/repos/"+spec.Repository+"/tarball/"+spec.CommitSHA, spec.SourceToken)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("download the source: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download the source: GitHub answered %s", resp.Status)
	}
	return unpack(resp.Body, dir)
}

func revoke(ctx context.Context, hc *http.Client, spec Spec) error {
	req, err := githubRequest(ctx, http.MethodDelete, spec.GitHubAPI+"/installation/token", spec.SourceToken)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("revoke the source token: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("revoke the source token: GitHub answered %s", resp.Status)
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
