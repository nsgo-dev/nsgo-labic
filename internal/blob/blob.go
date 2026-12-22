// Package blob keeps build packages in a directory or in an S3-compatible
// bucket.
package blob

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Store keeps files under keys that the control plane chooses. Keys use only
// letters, digits, dashes, underscores and slashes.
type Store interface {
	// Put stores the file at path. digest is its SHA-256 in hex.
	Put(ctx context.Context, key, path string, size int64, digest string) error
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	// Delete succeeds when the file is already gone.
	Delete(ctx context.Context, key string) error
	// Link returns an address that downloads the file under the name without
	// other credentials for a short time, or an empty string when the store has
	// no such addresses.
	Link(key, name string, now time.Time) string
}

// Dir keeps files below a directory.
type Dir string

func (d Dir) path(key string) string { return filepath.Join(string(d), filepath.FromSlash(key)) }

// Put moves the file, which must be on the same file system.
func (d Dir) Put(_ context.Context, key, path string, _ int64, _ string) error {
	target := d.path(key)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return os.Rename(path, target)
}

func (d Dir) Open(_ context.Context, key string) (io.ReadCloser, error) { return os.Open(d.path(key)) }

func (d Dir) Delete(_ context.Context, key string) error {
	if err := os.Remove(d.path(key)); err != nil && !os.IsNotExist(err) {
		return err
	}
	// Empty folders of the build and the workspace go too.
	for dir := filepath.Dir(d.path(key)); len(dir) > len(string(d)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break
		}
	}
	return nil
}

func (Dir) Link(string, string, time.Time) string { return "" }
