package publish

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo/cmd/nsgo/playpreflight"
)

// localPlayEnv passes only the developer's Google credentials to nsgo publish. In particular the child never receives the Cloud token.
func localPlayEnv() ([]string, error) {
	var env []string
	for _, name := range []string{"NSGO_PLAY_SERVICE_ACCOUNT", "GOOGLE_APPLICATION_CREDENTIALS"} {
		v := os.Getenv(name)
		if v == "" {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(v), "{") {
			abs, err := filepath.Abs(v)
			if err != nil {
				return nil, err
			}
			v = abs
		}
		return []string{name + "=" + v}, nil
	}
	// Resolve the default credentials file without granting access to the caller's home.
	dir, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	adc := filepath.Join(dir, ".config", "gcloud", "application_default_credentials.json")
	if _, err := os.Stat(adc); err == nil {
		env = append(env, "GOOGLE_APPLICATION_CREDENTIALS="+adc)
	}
	return env, nil
}

type playStatus struct {
	Play struct {
		PackageName string
		Tracks      []struct {
			Track    string
			Releases []struct {
				Status       string
				VersionCodes []string
			}
		}
	}
}

func (s playStatus) check(app string, number int) error {
	if s.Play.PackageName != app || app == "" || number < 1 {
		return errors.New("Play did not confirm the expected app")
	}
	released := false
	for _, track := range s.Play.Tracks {
		for _, release := range track.Releases {
			if track.Track == "production" && release.Status != "completed" {
				return errors.New("finish the existing Google Play production draft or rollout before submitting another version")
			}
			for _, code := range release.VersionCodes {
				n, err := strconv.ParseInt(code, 10, 64)
				if err != nil || n < 1 || n >= int64(number) {
					return errors.New("check the current Google Play version codes before another submission")
				}
				released = released || release.Status == "completed"
			}
		}
	}
	if !released {
		return errors.New("Google Play has no completed release. Finish the initial release in Play Console")
	}
	return nil
}

// CheckPlayAccess checks the owner account before starting a billable build and again immediately before a transfer.
func CheckPlayAccess(ctx context.Context, tool, dir, app string, number int) error {
	data, err := json.Marshal(map[string]string{"name": "CloudRelease", "id": app})
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(dir, "nsgo.yaml"), data, 0600); err != nil {
		return err
	}
	env, err := localPlayEnv()
	if err != nil {
		return err
	}
	p := submission{dir: dir, env: env}
	var status playStatus
	if err = p.run(ctx, tool, &status, "status", "-store", "play", "-json"); err != nil {
		return errors.New("cannot verify Google Play access with nsgo publish status. Authorize this app on the developer's runner and complete first release setup in Play Console")
	}
	return status.check(app, number)
}

func matchPlayBundle(b *playpreflight.Bundle, app, version string, number int) error {
	m := b.Manifest
	if m.Package != app || m.VersionName != version || m.VersionCode != int64(number) || number < 1 || b.SigningCert == nil || b.SigningError != "" || m.Debuggable || m.TestOnly {
		return errors.New("expected a signed release bundle matching the app, version and build number")
	}
	return nil
}

// LocalPlay validates the signed package independently of the issuing project. Only an explicit submission can read the owner's Play credentials.
func LocalPlay(ctx context.Context, tool, file, app, version string, number int, submit bool) error {
	b, err := playpreflight.ReadBundleFile(file)
	if err != nil {
		return err
	}
	if err = matchPlayBundle(b, app, version, number); err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err = io.Copy(sum, f); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "nsgo-play-publish-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file, err = filepath.Abs(file)
	if err != nil {
		return err
	}
	p := submission{dir: dir, file: file, app: app, version: version, releaseName: playName(version, fmt.Sprintf("%x", sum.Sum(nil)))}
	var report struct {
		Package string
		Passed  bool
	}
	if err = p.run(ctx, tool, &report, p.preflightArgs()...); err != nil || !report.Passed || report.Package != app {
		return errors.New("Android store preflight failed or package ID mismatch")
	}
	args := p.uploadArgs()
	var plan uploadReceipt
	if err = p.run(ctx, tool, &plan, append([]string{"-dry-run"}, args...)...); err != nil || !plan.OK || !plan.DryRun || plan.Command != "publish android" || plan.Schema != 1 {
		return errors.New("nsgo publish could not validate the Play production upload")
	}
	if !submit {
		return nil
	}
	if err = CheckPlayAccess(ctx, tool, p.dir, app, number); err != nil {
		return err
	}
	p.env, err = localPlayEnv()
	if err != nil {
		return err
	}
	var receipt uploadReceipt
	if p.run(ctx, tool, &receipt, args...) != nil || !p.validReceipt(receipt) || receipt.Play.Code != int64(number) {
		return errVerifyStore
	}
	return nil
}
