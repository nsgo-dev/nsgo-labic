package publish

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/cmd/nsgo/playpreflight"
)

func TestLocalPlayBundle(t *testing.T) {
	b := playpreflight.Bundle{Manifest: playpreflight.Manifest{Package: "dev.nsgo.gallery", VersionName: "1.0.0", VersionCode: 8}, SigningCert: &playpreflight.SigningCert{Fingerprint: "abcd"}}
	check := func(b playpreflight.Bundle) error { return matchPlayBundle(&b, "dev.nsgo.gallery", "1.0.0", 8) }
	if err := check(b); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*playpreflight.Bundle){
		func(b *playpreflight.Bundle) { b.Manifest.Package = "other.app" },
		func(b *playpreflight.Bundle) { b.Manifest.VersionCode++ },
		func(b *playpreflight.Bundle) { b.Manifest.VersionName = "1.0.1" },
		func(b *playpreflight.Bundle) { b.Manifest.Debuggable = true },
		func(b *playpreflight.Bundle) { b.Manifest.TestOnly = true },
		func(b *playpreflight.Bundle) { b.SigningCert = nil },
		func(b *playpreflight.Bundle) { b.SigningError = "invalid signature" },
	} {
		other := b
		change(&other)
		if check(other) == nil {
			t.Fatal("invalid Play package accepted")
		}
	}
}

func TestLocalPlayStatus(t *testing.T) {
	var status playStatus
	if err := json.Unmarshal([]byte(`{"play":{"packageName":"dev.nsgo.gallery","tracks":[{"track":"production","releases":[{"status":"completed","versionCodes":["6","7"]}]},{"track":"internal","releases":[{"status":"draft","versionCodes":["8"]}]}]}}`), &status); err != nil {
		t.Fatal(err)
	}
	if err := status.check("dev.nsgo.gallery", 9); err != nil {
		t.Fatal(err)
	}
	if status.check("dev.nsgo.gallery", 8) == nil || status.check("dev.nsgo.gallery", 7) == nil || status.check("dev.other.app", 9) == nil {
		t.Fatal("wrong package or existing code accepted")
	}
	for _, state := range []string{"draft", "inProgress", "halted"} {
		status.Play.Tracks[0].Releases[0].Status = state
		if status.check("dev.nsgo.gallery", 9) == nil {
			t.Fatal("would overwrite a production draft or rollout")
		}
	}
	status.Play.Tracks[0].Releases[0].Status = "completed"
	status.Play.Tracks[1].Releases[0].VersionCodes[0] = "invalid"
	if status.check("dev.nsgo.gallery", 9) == nil {
		t.Fatal("malformed response accepted")
	}
	status.Play.Tracks = nil
	if status.check("dev.nsgo.gallery", 9) == nil {
		t.Fatal("app without an initial release accepted")
	}
}

func TestLocalPlayCredentials(t *testing.T) {
	t.Setenv("NSGO_CLOUD_TOKEN", "unrelated")
	t.Setenv("NSGO_PLAY_SERVICE_ACCOUNT", "account.json")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "other.json")
	env, err := localPlayEnv()
	if err != nil || len(env) != 1 || !strings.HasPrefix(env[0], "NSGO_PLAY_SERVICE_ACCOUNT=") || !filepath.IsAbs(strings.TrimPrefix(env[0], "NSGO_PLAY_SERVICE_ACCOUNT=")) {
		t.Fatal("incorrect credential selection")
	}
}

func TestLocalPlayPreview(t *testing.T) {
	file := os.Getenv("NSGO_TEST_PLAY_AAB")
	if file == "" {
		t.Skip("requires a signed App Bundle")
	}
	b, err := playpreflight.ReadBundleFile(file)
	if err != nil {
		t.Fatal(err)
	}
	m := b.Manifest
	if err := LocalPlay(t.Context(), "nsgo", file, m.Package, m.VersionName, int(m.VersionCode), false); err != nil {
		t.Fatal(err)
	}
}
