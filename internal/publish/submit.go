package publish

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	plistfmt "howett.net/plist"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const FastlaneVersion = "2.243.1"

// Submit runs only a trusted executable with a fresh home and no checkout or build environment. Store tool output can contain credentials and is never forwarded to build logs.
func Submit(ctx context.Context, tool string, vault *secretbox.Vault, packages blob.Store, arts []store.BuildArtifact, tr store.BuildTrigger, tag string) (string, error) {
	auth, err := Open(ctx, vault, tr)
	if err != nil {
		return "failed", errors.New("cannot open publishing authorization")
	}
	return submitAuthorized(ctx, tool, packages, arts, tr, tag, auth, "")
}

type packageReader interface {
	Open(context.Context, string) (io.ReadCloser, error)
}

func submitAuthorized(ctx context.Context, tool string, packages packageReader, arts []store.BuildArtifact, tr store.BuildTrigger, tag string, auth Authorization, uploadNumber string) (string, error) {
	dir, err := os.MkdirTemp("", "labic-submit-")
	if err != nil {
		return "failed", err
	}
	defer os.RemoveAll(dir)
	args, err := prepareSubmission(ctx, dir, packages, arts, tr, tag, auth, uploadNumber)
	if err != nil {
		return "failed", err
	}
	cmd := exec.CommandContext(ctx, tool, append([]string{"_" + FastlaneVersion + "_"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "LANG=en_US.UTF-8", "CI=true", "FASTLANE_OPT_OUT_USAGE=1", "FASTLANE_SKIP_UPDATE_CHECK=1", "FASTLANE_DISABLE_COLORS=1"}
	for _, key := range []string{"PATH", "GEM_HOME", "GEM_PATH", "DEVELOPER_DIR"} {
		if v := os.Getenv(key); v != "" {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	if err := cmd.Start(); err != nil {
		return "failed", err
	}
	if err := cmd.Wait(); err != nil {
		return "unknown", errors.New("check the store before another submission")
	}
	if uploadNumber != "" {
		return "uploaded", nil
	}
	return "submitted", nil
}

func prepareSubmission(ctx context.Context, dir string, packages packageReader, arts []store.BuildArtifact, tr store.BuildTrigger, tag string, auth Authorization, uploadNumber string) ([]string, error) {
	version := tr.ReleaseVersion(tag)
	if version == "" || uploadNumber != "" && tr.Target != "ios" {
		return nil, errors.New("not a release tag")
	}
	a, err := StoreArtifact(arts, tr.Target)
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(filepath.Ext(a.Name))
	src, err := packages.Open(ctx, a.StorageKey)
	if err != nil {
		return nil, errors.New("store package is not readable")
	}
	defer src.Close()
	file := filepath.Join(dir, "app"+ext)
	out, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	sum := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, sum), io.LimitReader(src, a.Size+1))
	if err = out.Close(); err != nil {
		return nil, err
	}
	if copyErr != nil || n != a.Size || fmt.Sprintf("%x", sum.Sum(nil)) != a.SHA256 {
		return nil, errors.New("store package digest mismatch")
	}
	key := filepath.Join(dir, "key.json")
	if err = os.WriteFile(key, auth.Key, 0600); err != nil {
		return nil, err
	}
	if ext == ".aab" {
		return []string{"supply", "--version_name", playName(version, a.SHA256), "--package_name", tr.StoreApp, "--json_key", key, "--aab", file, "--track", "production", "--release_status", "completed", "--changes_not_sent_for_review", "false", "--rescue_changes_not_sent_for_review", "false", "--skip_upload_metadata", "true", "--skip_upload_images", "true", "--skip_upload_screenshots", "true", "--skip_upload_changelogs", "true"}, nil
	}
	if _, err = InspectIPA(file, tr.StoreApp, version, uploadNumber); err != nil {
		return nil, err
	}
	if uploadNumber != "" {
		return []string{"pilot", "upload", "--api_key_path", key, "--app_identifier", tr.StoreApp, "--ipa", file, "--skip_submission", "true", "--skip_waiting_for_build_processing", "true"}, nil
	}
	metadata := filepath.Join(dir, "metadata")
	if !filepath.IsLocal(auth.Locale) || strings.ContainsAny(auth.Locale, "./\\") {
		return nil, errors.New("invalid locale")
	}
	locale := filepath.Join(metadata, auth.Locale)
	if err = os.MkdirAll(locale, 0700); err != nil {
		return nil, err
	}
	notes := strings.ReplaceAll(auth.Notes, "{version}", version)
	if err = os.WriteFile(filepath.Join(locale, "release_notes.txt"), []byte(notes), 0600); err != nil {
		return nil, err
	}
	return []string{"deliver", "--api_key_path", key, "--app_identifier", tr.StoreApp, "--app_version", version, "--ipa", file, "--metadata_path", metadata, "--skip_screenshots", "true", "--force", "true", "--precheck_include_in_app_purchases", "false", "--submit_for_review", "true", "--automatic_release", "true"}, nil
}

// InspectIPA reads the exact build number from the signed archive, including on Linux.
func InspectIPA(file, app, version, number string) (string, error) {
	z, err := zip.OpenReader(file)
	if err != nil {
		return "", err
	}
	defer z.Close()
	var plist *zip.File
	for _, f := range z.File {
		if ok, _ := filepath.Match("Payload/*.app/Info.plist", f.Name); ok {
			if plist != nil {
				return "", errors.New("ambiguous app bundle")
			}
			plist = f
		}
	}
	if plist == nil || plist.UncompressedSize64 > 1<<20 {
		return "", errors.New("missing or oversized Info.plist")
	}
	in, err := plist.Open()
	if err != nil {
		return "", err
	}
	defer in.Close()
	data, err := io.ReadAll(io.LimitReader(in, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return "", errors.New("invalid Info.plist")
	}
	var info struct{ CFBundleIdentifier, CFBundleShortVersionString, CFBundleVersion string }
	if _, err = plistfmt.Unmarshal(data, &info); err != nil || info.CFBundleIdentifier != app || info.CFBundleShortVersionString != version || info.CFBundleVersion == "" || number != "" && info.CFBundleVersion != number {
		return "", errors.New("IPA bundle ID or version does not match the release")
	}
	return info.CFBundleVersion, nil
}

// StoreArtifact selects the only usable store package for the requested platform.
func StoreArtifact(arts []store.BuildArtifact, target string) (*store.BuildArtifact, error) {
	ext := ".aab"
	if target == "ios" {
		ext = ".ipa"
	} else if target != "android_arm64" {
		return nil, errors.New("unsupported store target")
	}
	var a *store.BuildArtifact
	for i := range arts {
		if strings.EqualFold(filepath.Ext(arts[i].Name), ext) {
			if a != nil {
				return nil, errors.New("more than one store package")
			}
			a = &arts[i]
		}
	}
	if a == nil || a.Pending || a.Size <= 0 || !a.ExpiresAt.After(time.Now()) {
		return nil, errors.New("store package is missing or expired")
	}
	return a, nil
}
