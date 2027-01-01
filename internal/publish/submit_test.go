package publish

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestPrepareStores(t *testing.T) {
	for _, target := range []string{"ios", "android_arm64"} {
		t.Run(target, func(t *testing.T) {
			if target == "ios" && runtime.GOOS != "darwin" {
				t.Skip("plutil needs the Apple SDK host")
			}
			var data bytes.Buffer
			w := zip.NewWriter(&data)
			path := "base/manifest/AndroidManifest.xml"
			ext := ".aab"
			if target == "ios" {
				path = "Payload/Notes.app/Info.plist"
				ext = ".ipa"
			}
			entry, err := w.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprint(entry, `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>dev.example.notes</string><key>CFBundleShortVersionString</key><string>1.2.3</string><key>CFBundleVersion</key><string>5</string></dict></plist>`)
			if err = w.Close(); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			if err = os.WriteFile(filepath.Join(root, "package"), data.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			a := store.BuildArtifact{StorageKey: "package", Name: "notes" + ext, Size: int64(data.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(data.Bytes())), ExpiresAt: time.Now().Add(time.Hour)}
			tr := store.BuildTrigger{Target: target, Pattern: "v*", StoreApp: "dev.example.notes"}
			auth := Authorization{Locale: "en-US", Notes: "Updates for {version}"}
			prepare := func(arts ...store.BuildArtifact) ([]string, error) {
				return prepareSubmission(t.Context(), t.TempDir(), blob.Dir(root), arts, tr, "v1.2.3", auth, "")
			}
			args, err := prepare(a)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"supply", "--track", "production", "--release_status", "completed", "--changes_not_sent_for_review", "false", "--rescue_changes_not_sent_for_review"}
			if target == "ios" {
				candidate := func(number string) ([]string, error) {
					return prepareSubmission(t.Context(), t.TempDir(), blob.Dir(root), []store.BuildArtifact{a}, tr, "v1.2.3", auth, number)
				}
				if _, err := candidate("4"); err == nil {
					t.Fatal("wrong candidate build")
				}
				upload, err := candidate("5")
				if err != nil || upload[0] != "pilot" || upload[1] != "upload" || !slices.Contains(upload, "--skip_submission") || slices.Contains(upload, "--submit_for_review") || slices.Contains(upload, "--automatic_release") {
					t.Fatalf("unexpected candidate arguments %v %v", upload, err)
				}
				want = []string{"deliver", "--automatic_release", "true", "--submit_for_review", "--ipa"}
			}
			for _, v := range want {
				if !slices.Contains(args, v) {
					t.Fatalf("missing %s", v)
				}
			}
			scoped := tr
			scoped.AppDir, scoped.Pattern = "examples/gallery", "examples/gallery/v*"
			if _, err := prepareSubmission(t.Context(), t.TempDir(), blob.Dir(root), []store.BuildArtifact{a}, scoped, "examples/gallery/v1.2.3", auth, ""); err != nil {
				t.Fatal(err)
			}
			for _, tag := range []string{"v1.2.3", "examples/other/v1.2.3", "examples/gallery/v1.2.3-beta"} {
				if _, err := prepareSubmission(t.Context(), t.TempDir(), blob.Dir(root), []store.BuildArtifact{a}, scoped, tag, auth, ""); err == nil {
					t.Fatalf("accepted tag %s outside the release scope", tag)
				}
			}
			if _, err := prepare(a, a); err == nil {
				t.Fatal("accepted two packages")
			}
			a.SHA256 = strings.Repeat("0", 64)
			if _, err := prepare(a); err == nil {
				t.Fatal("accepted a corrupt package")
			}
		})
	}
}
