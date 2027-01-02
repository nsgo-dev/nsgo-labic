package publish

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
			prepare := func(arts ...store.BuildArtifact) (*submission, error) {
				return prepareSubmission(t.Context(), t.TempDir(), blob.Dir(root), arts, tr, "v1.2.3", auth, "")
			}
			plan, err := prepare(a)
			if err != nil {
				t.Fatal(err)
			}
			args := plan.uploadArgs()
			want := []string{"-target", "android", "-release-name", playName("1.2.3", a.SHA256), "-track", "production", "-json"}
			if target == "ios" {
				if plan.number != "5" || plan.version != "1.2.3" {
					t.Fatal("wrong signed identity")
				}
				notes, err := os.ReadFile(filepath.Join(plan.dir, "notes.txt"))
				if err != nil || string(notes) != "Updates for 1.2.3" {
					t.Fatalf("notes %q: %v", notes, err)
				}
				if !slices.Contains(plan.reviewArgs(), "en-US=notes.txt") || !slices.Contains(plan.reviewArgs(), "5") || !slices.Contains(plan.prepareArgs(), "-prepare-review") {
					t.Fatal("review configuration missing")
				}
				candidate := func(number string) (*submission, error) {
					return prepareSubmission(t.Context(), t.TempDir(), blob.Dir(root), []store.BuildArtifact{a}, tr, "v1.2.3", auth, number)
				}
				if _, err := candidate("4"); err == nil {
					t.Fatal("wrong candidate build")
				}
				upload, err := candidate("5")
				if err != nil || !slices.Equal(upload.uploadArgs(), []string{"ios", "-submit=false", "-json", upload.file}) || !upload.uploadOnly {
					t.Fatal("unexpected candidate")
				}
				want = []string{"ios", "-submit=false", "-json", plan.file}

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

func TestStoreReceipts(t *testing.T) {
	p := submission{app: "dev.example.notes", releaseName: "1.0 (abc)"}
	var r uploadReceipt
	if err := json.Unmarshal([]byte(`{"ok":true,"schema_version":1,"action":"upload","command":"publish android","google_play":{"package":"dev.example.notes","track":"production","status":"completed","release_name":"1.0 (abc)","version_code":7,"committed":true}}`), &r); err != nil || !p.validReceipt(r) {
		t.Fatal("production receipt", err)
	}
	for _, mutate := range []func(*uploadReceipt){
		func(r *uploadReceipt) { r.Play.Package = "dev.example.other" },
		func(r *uploadReceipt) { r.Play.Committed = false },
		func(r *uploadReceipt) { r.Play.Track = "internal" },
		func(r *uploadReceipt) { r.Play.Held = true },
		func(r *uploadReceipt) { r.Play.Release = "other" },
		func(r *uploadReceipt) { r.DryRun = true },
	} {
		bad := r
		mutate(&bad)
		if p.validReceipt(bad) {
			t.Fatal("invalid production receipt accepted")
		}
	}
	p.number = "7"
	p.version = "1.0"
	if err := json.Unmarshal([]byte(`{"ok":true,"schema_version":1,"action":"upload","command":"publish ios","app_store":{"bundle_id":"dev.example.notes","platform":"IOS","version":"1.0","build_number":"7","build_id":"b7","processing_state":"VALID"}}`), &r); err != nil || !p.validReceipt(r) {
		t.Fatal("Apple receipt", err)
	}
	r.AppStore.State = "PROCESSING"
	if p.validReceipt(r) {
		t.Fatal("accepted unprocessed build")
	}
	var plan applePlan
	if err := json.Unmarshal([]byte(`{"app_id":"dev.example.notes","version":"1.0","stores":[{"store":"appstore","platform":"IOS","bundle_id":"dev.example.notes","steps":[{"id":"appstore.upload","action":"reuse","resource_id":"b7"},{"id":"appstore.attach_build","action":"unchanged","resource_id":"b7"}]}]}`), &plan); err != nil || !p.attached(plan, "b7") || p.attached(plan, "b8") {
		t.Fatal("build association", err)
	}
	plan.Stores[0].Steps[1].Resource = "b8"
	if p.attached(plan, "b7") {
		t.Fatal("accepted different attached build")
	}
}
