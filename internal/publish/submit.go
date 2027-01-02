package publish

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	p, err := prepareSubmission(ctx, dir, packages, arts, tr, tag, auth, uploadNumber)
	if err != nil {
		return "failed", err
	}
	if p.number == "" {
		var report struct {
			Package string
			Passed  bool
		}
		if err := p.run(ctx, tool, &report, p.preflightArgs()...); err != nil || !report.Passed || report.Package != p.app {
			return "failed", errors.New("Android store preflight failed or package ID mismatch")
		}
	}
	if err := p.credentials(auth.Key); err != nil {
		return "failed", err
	}
	var receipt uploadReceipt
	if err := p.run(ctx, tool, &receipt, p.uploadArgs()...); err != nil {
		var startErr *os.PathError
		if errors.As(err, &startErr) {
			return "failed", errors.New("cannot start nsgo publish")
		}
		return "unknown", errVerifyStore
	}
	if !p.validReceipt(receipt) {
		return "unknown", errVerifyStore
	}
	if p.uploadOnly {
		return "uploaded", nil
	}
	if p.number != "" {
		if err := p.submitApple(ctx, tool, receipt.AppStore.BuildID); err != nil {
			return "unknown", errVerifyStore
		}
	}
	return "submitted", nil
}

var errVerifyStore = errors.New("check the store before another submission")

type submission struct {
	dir, file, app, version, number, locale, releaseName string
	uploadOnly                                           bool
	env                                                  []string
}

func prepareSubmission(ctx context.Context, dir string, packages packageReader, arts []store.BuildArtifact, tr store.BuildTrigger, tag string, auth Authorization, uploadNumber string) (*submission, error) {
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
	p := &submission{dir: dir, file: file, app: tr.StoreApp, version: version, uploadOnly: uploadNumber != ""}
	if ext == ".aab" {
		p.releaseName = playName(version, a.SHA256)
		return p, nil
	}
	p.number, err = InspectIPA(file, tr.StoreApp, version, uploadNumber)
	if err != nil {
		return nil, err
	}
	if p.uploadOnly {
		return p, nil
	}
	if !filepath.IsLocal(auth.Locale) || strings.ContainsAny(auth.Locale, "./\\=") || strings.TrimSpace(auth.Notes) == "" {
		return nil, errors.New("invalid release locale or notes")
	}
	p.locale = auth.Locale
	manifest, err := json.Marshal(map[string]string{"id": p.app, "name": "CloudRelease", "version": version})
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(dir, "nsgo.yaml"), manifest, 0600); err != nil {
		return nil, err
	}
	if err = os.Mkdir(filepath.Join(dir, "metadata"), 0700); err != nil {
		return nil, err
	}
	const listing = "version: 1\napp_store:\n  platform: ios\n  release_type: after_approval\n"
	if err = os.WriteFile(filepath.Join(dir, "metadata", "listing.yaml"), []byte(listing), 0600); err != nil {
		return nil, err
	}
	notes := strings.ReplaceAll(auth.Notes, "{version}", version)
	if err = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte(notes), 0600); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *submission) credentials(key []byte) error {
	if p.number == "" {
		path := filepath.Join(p.dir, "account.json")
		p.env = []string{"NSGO_PLAY_SERVICE_ACCOUNT=" + path}
		return os.WriteFile(path, key, 0600)
	}
	return p.appleCredentials(key)
}

func (p *submission) appleCredentials(key []byte) error {
	var apple struct {
		ID     string `json:"key_id"`
		Issuer string `json:"issuer_id"`
		Key    string `json:"key"`
	}
	if json.Unmarshal(key, &apple) != nil || apple.ID == "" || apple.Issuer == "" || apple.Key == "" {
		return errors.New("invalid Apple credentials")
	}
	path := filepath.Join(p.dir, "api.p8")
	p.env = []string{"NSGO_APP_STORE_KEY=" + path, "NSGO_APP_STORE_KEY_ID=" + apple.ID, "NSGO_APP_STORE_ISSUER=" + apple.Issuer}
	return os.WriteFile(path, []byte(apple.Key), 0600)
}

func (p *submission) run(ctx context.Context, tool string, result any, args ...string) error {
	cmd := exec.CommandContext(ctx, tool, append([]string{"publish"}, args...)...)
	cmd.Dir = p.dir
	cmd.Env = []string{"HOME=" + p.dir, "TMPDIR=" + p.dir, "LANG=en_US.UTF-8", "CI=true"}
	for _, key := range []string{"PATH", "DEVELOPER_DIR"} {
		if v := os.Getenv(key); v != "" {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	cmd.Env = append(cmd.Env, p.env...)
	if result == nil {
		return cmd.Run()
	}
	out, err := cmd.Output()
	if err != nil {
		return err
	}
	return json.Unmarshal(out, result)
}

func (p *submission) preflightArgs() []string {
	return []string{"preflight", "-scanners", "manifest,native-libs,permissions,policy", "-json", p.file}
}
func (p *submission) uploadArgs() []string {
	if p.number == "" {
		return []string{"-target", "android", "-track", "production", "-release-name", p.releaseName, "-changes-not-sent-for-review=false", "-json", p.file}
	}
	return []string{"ios", "-submit=false", "-json", p.file}
}
func (p *submission) prepareArgs() []string {
	return []string{"release", "-store", "appstore", "-platform", "ios", "-version", p.version, "-apple-file", p.file, "-submit=false", "-prepare-review", "-json"}
}
func (p *submission) reviewArgs() []string {
	return []string{"review", "-platform", "ios", "-version", p.version, "-build", p.number, "-listings", "metadata", "-whats-new", p.locale + "=notes.txt"}
}

type uploadReceipt struct {
	OK              bool
	Schema          int `json:"schema_version"`
	Action, Command string
	DryRun          bool `json:"dry_run"`
	AppStore        struct {
		Bundle            string `json:"bundle_id"`
		Number            string `json:"build_number"`
		BuildID           string `json:"build_id"`
		State             string `json:"processing_state"`
		Version, Platform string
	} `json:"app_store"`
	Play struct {
		Package, Track, Status string
		Release                string `json:"release_name"`
		Code                   int64  `json:"version_code"`
		Committed              bool
		Held                   bool `json:"changes_not_sent_for_review"`
	} `json:"google_play"`
}

func (p *submission) validReceipt(r uploadReceipt) bool {
	if !r.OK || r.Schema != 1 || r.Action != "upload" || r.DryRun {
		return false
	}
	if p.number == "" {
		a := r.Play
		return r.Command == "publish android" && a.Package == p.app && a.Track == "production" && a.Status == "completed" && a.Release == p.releaseName && a.Code > 0 && a.Committed && !a.Held
	}
	a := r.AppStore
	return r.Command == "publish ios" && a.Platform == "IOS" && a.Bundle == p.app && a.Version == p.version && a.Number == p.number && a.BuildID != "" && a.State == "VALID"
}

type applePlan struct {
	App     string `json:"app_id"`
	Version string
	DryRun  bool `json:"dry_run"`
	Stores  []struct {
		Store    string
		Bundle   string `json:"bundle_id"`
		Platform string
		Steps    []struct {
			ID, Action string
			Resource   string `json:"resource_id"`
		}
	}
}

func (p *submission) attached(plan applePlan, id string) bool {
	if plan.App != p.app || plan.Version != p.version || len(plan.Stores) != 1 || id == "" {
		return false
	}
	s := plan.Stores[0]
	if s.Store != "appstore" || s.Platform != "IOS" || s.Bundle != p.app {
		return false
	}
	var reused, attached bool
	for _, step := range s.Steps {
		switch step.ID {
		case "appstore.upload":
			reused = step.Action == "reuse" && step.Resource == id
		case "appstore.attach_build":
			attached = step.Action == "unchanged" && step.Resource == id
		}
	}
	return reused && attached
}

func (p *submission) submitApple(ctx context.Context, tool, id string) error {
	var prepared applePlan
	if err := p.run(ctx, tool, &prepared, p.prepareArgs()...); err != nil || prepared.DryRun {
		return errVerifyStore
	}
	if !p.checkAttachment(ctx, tool, id) {
		return errVerifyStore
	}
	if err := p.run(ctx, tool, nil, p.reviewArgs()...); err != nil {
		return errVerifyStore
	}
	var report struct {
		AppStore struct {
			App     struct{ BundleID string }
			Version struct{ Version, Platform, ReleaseType, State string }
		}
	}
	if err := p.run(ctx, tool, &report, "status", "-store", "appstore", "-platform", "ios", "-json"); err != nil {
		return errVerifyStore
	}
	v := report.AppStore.Version
	if report.AppStore.App.BundleID != p.app || v.Version != p.version || v.Platform != "IOS" || v.ReleaseType != "AFTER_APPROVAL" || (v.State != "WAITING_FOR_REVIEW" && v.State != "IN_REVIEW") || !p.checkAttachment(ctx, tool, id) {
		return errVerifyStore
	}
	return nil
}

func (p *submission) checkAttachment(ctx context.Context, tool, id string) bool {
	var plan applePlan
	return p.run(ctx, tool, &plan, append(p.prepareArgs(), "-plan")...) == nil && plan.DryRun && p.attached(plan, id)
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
