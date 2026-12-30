package buildrunner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archiveOf(t *testing.T, headers ...tar.Header) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, header := range headers {
		body := "body"
		if header.Typeflag == tar.TypeReg {
			header.Size = int64(len(body))
		}
		header.Mode = 0o644
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeReg {
			tw.Write([]byte(body))
		}
	}
	tw.Close()
	gz.Close()
	return &buf
}

func TestUnpackStaysInside(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "source")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unpack(archiveOf(t,
		tar.Header{Name: "top/", Typeflag: tar.TypeDir},
		tar.Header{Name: "top/a/b.txt", Typeflag: tar.TypeReg},
		tar.Header{Name: "top/link", Typeflag: tar.TypeSymlink, Linkname: "a/b.txt"},
	), dir); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "link")); err != nil || string(body) != "body" {
		t.Fatalf("link = %q, %v", body, err)
	}
	for name, headers := range map[string][]tar.Header{
		"parent path": {{Name: "top/../../escape", Typeflag: tar.TypeReg}},
		"through link": {
			{Name: "top/out", Typeflag: tar.TypeSymlink, Linkname: ".."},
			{Name: "top/out/escape", Typeflag: tar.TypeReg},
		},
	} {
		if err := unpack(archiveOf(t, headers...), dir); err == nil {
			t.Errorf("%s was accepted", name)
		}
		if _, err := os.Stat(filepath.Join(parent, "escape")); err == nil {
			t.Fatalf("%s wrote outside the source", name)
		}
	}
}

func TestSecretFileCannotFollowLink(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "source")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(parent, filepath.Join(dir, "assets")); err != nil {
		t.Skip(err)
	}
	if _, err := applySecrets([]Secret{{Kind: SecretFile, Name: "assets/key.pfx", Value: []byte("k")}}, dir); err == nil {
		t.Fatal("a signing file followed a link out of the source")
	}
}

func TestLogsMaskSecretsAndSplitLines(t *testing.T) {
	w := newLogWriter(Spec{Secrets: []Secret{{Value: []byte("first-line\nsecond-line")}, {Value: []byte("ab")}}})
	w.Write([]byte("one first-"))
	w.Write([]byte("line\nabc second-line\nc2Vjb25k tail"))
	if got := strings.Join(w.take(false), "|"); got != "one [masked]|abc [masked]" {
		t.Fatalf("lines = %q", got)
	}
	if got := w.take(true); len(got) != 1 || got[0] != "c2Vjb25k tail" {
		t.Fatalf("tail = %q", got)
	}
	w.Write([]byte(strings.Repeat("x\n", MaxLogLines+5)))
	if first, second := w.take(false), w.take(false); len(first) != MaxLogLines || len(second) != 5 {
		t.Fatalf("batches = %d, %d", len(first), len(second))
	}
}

func TestRemoveAllDeletesReadOnlyDirectories(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work")
	module := filepath.Join(dir, "mod", "example.com@v1")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "a.go"), nil, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(module, 0o555); err != nil {
		t.Fatal(err)
	}
	removeAll(dir)
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the directory still exists")
	}
}
