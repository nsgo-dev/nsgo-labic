package buildrunner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
