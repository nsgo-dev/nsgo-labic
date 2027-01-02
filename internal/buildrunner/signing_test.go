package buildrunner

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

func certificate(t *testing.T, role, identity string) signing.Credential {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: identity}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	file, err := pkcs12.Modern.Encode(key, cert, nil, "p12-password")
	if err != nil {
		t.Fatal(err)
	}
	return signing.Credential{Kind: signing.AppleCertificate, Name: role, Identity: identity, File: file, Password: "p12-password"}
}

func TestPrepareSigning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the security stand-in is a shell script")
	}
	const developerID = "Developer ID Application: Example (TEAM123456)"
	distribution := certificate(t, signing.Distribution, "Apple Distribution: Example (TEAM123456)")
	apiKey := signing.Credential{Kind: signing.AppleAPIKey, Name: signing.OnlyName, File: []byte("key"), KeyID: "ABCDE12345", Issuer: "issuer"}
	for _, tc := range []struct {
		name        string
		target      string
		channel     string
		credentials []signing.Credential
		// args and env use DIR for the directory of the credentials.
		args     []string
		env      []string
		fetches  bool
		keychain bool
	}{
		{"nothing", "ios", "", nil, nil, nil, false, false},
		{"windows", "windows_x64", "", []signing.Credential{{Kind: signing.WindowsCertificate, File: []byte("pfx"), Password: "one"}},
			[]string{"-certificate", "DIR/windows.pfx"}, []string{"NSGO_CERTIFICATE_PASSWORD=one"}, false, false},
		{"android", "android_arm64", "", []signing.Credential{{Kind: signing.AndroidKeystore, File: []byte("jks"), Password: "one", KeyPassword: "two", Alias: "release"}},
			[]string{"-keystore", "DIR/android.keystore", "-key-alias", "release"}, []string{"NSGO_KEYSTORE_PASSWORD=one", "NSGO_KEY_PASSWORD=two"}, false, false},
		{"notarized mac", "macos_universal", "", []signing.Credential{certificate(t, signing.DeveloperID, developerID), apiKey},
			[]string{"-sign", developerID}, []string{"NSGO_NOTARY_KEY=DIR/AuthKey_ABCDE12345.p8", "NSGO_NOTARY_KEY_ID=ABCDE12345", "NSGO_NOTARY_ISSUER=issuer"}, false, true},
		{"ios with a profile", "ios", "store", []signing.Credential{distribution, apiKey, {Kind: signing.AppleProfile, Name: "ios", File: []byte("profile")}},
			[]string{"-profile", "DIR/ios.mobileprovision"}, nil, false, true},
		{"ios without a profile", "ios", "store", []signing.Credential{distribution, apiKey}, nil, nil, true, true},
		{"mac store without an installer certificate", "macos_arm64", "store", []signing.Credential{distribution, apiKey}, nil, nil, false, true},
		{"api key alone", "ios", "store", []signing.Credential{apiKey}, nil, nil, false, false},
		{"mac without credentials", "macos_arm64", "", nil, []string{"-sign", "-", "-notarize", ""}, nil, false, false},
		{"mac with an api key alone", "macos_x64", "", []signing.Credential{apiKey}, []string{"-sign", "-", "-notarize", ""}, nil, false, false},
		{"mac store without credentials", "macos_arm64", "store", nil, nil, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools, work := t.TempDir(), t.TempDir()
			log := filepath.Join(tools, "log")
			security := filepath.Join(tools, "security")
			script := "#!/bin/sh\necho \"$HOME $*\" >>'" + log + "'\n[ \"$*\" != 'list-keychains -d user' ] || echo '    \"/Users/me/login.keychain-db\"'\n"
			if err := os.WriteFile(security, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			runner := &Runner{WorkDir: work, Security: security}
			home := filepath.Join(work, "home")
			var logs bytes.Buffer
			setup, err := runner.prepareSigning(context.Background(), Spec{Target: tc.target, Channel: tc.channel, Signing: tc.credentials}, []string{"HOME=" + home}, &logs)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(work, "signing")
			clean := func(values []string) []string {
				out := []string{}
				for _, value := range values {
					out = append(out, strings.ReplaceAll(value, dir, "DIR"))
				}
				return out
			}
			if !slices.Equal(clean(setup.args), tc.args) || !slices.Equal(clean(setup.env), tc.env) || setup.fetchProfiles != tc.fetches {
				t.Fatalf("args = %q, env = %q, fetch = %v", setup.args, setup.env, setup.fetchProfiles)
			}
			if tc.fetches && !slices.Contains(clean(setup.fetchEnv), "NSGO_APPLE_CERTIFICATE=DIR/distribution.p12") {
				t.Fatalf("fetch env = %q", clean(setup.fetchEnv))
			}
			setup.close()
			raw, _ := os.ReadFile(log)
			calls := string(raw)
			if !tc.keychain {
				if calls != "" {
					t.Fatalf("security was called:\n%s", calls)
				}
				return
			}
			for _, want := range []string{
				"create-keychain -p ", "import " + dir, "set-key-partition-list ",
				"list-keychains -d user -s " + dir + "/build.keychain-db /Users/me/login.keychain-db",
				"delete-keychain " + dir + "/build.keychain-db",
			} {
				if !strings.Contains(calls, home+" "+want) {
					t.Errorf("%q is missing in:\n%s", want, calls)
				}
			}
			if strings.Contains(logs.String(), "p12-password") {
				t.Error("the log shows a password")
			}
		})
	}
}

// Where there is no keychain, nsgo takes the certificates from files that variables name.
func TestPrepareSigningWithoutKeychain(t *testing.T) {
	const developerID = "Developer ID Application: Example (TEAM123456)"
	distribution := certificate(t, signing.Distribution, "Apple Distribution: Example (TEAM123456)")
	installer := certificate(t, signing.Installer, "3rd Party Mac Developer Installer: Example (TEAM123456)")
	profile := func(name string) signing.Credential {
		return signing.Credential{Kind: signing.AppleProfile, Name: name, File: []byte("profile")}
	}
	app := []string{"NSGO_APPLE_CERTIFICATE=DIR/distribution.p12", "NSGO_APPLE_CERTIFICATE_PASSWORD=p12-password"}
	for _, tc := range []struct {
		name, target, channel string
		credentials           []signing.Credential
		args, env             []string
	}{
		{"ios", "ios", "", []signing.Credential{distribution, profile("ios")}, []string{"-profile", "DIR/ios.mobileprovision"}, app},
		{"developer id", "macos_universal", "", []signing.Credential{certificate(t, signing.DeveloperID, developerID)}, []string{"-sign", developerID},
			[]string{"NSGO_APPLE_CERTIFICATE=DIR/developer_id.p12", "NSGO_APPLE_CERTIFICATE_PASSWORD=p12-password"}},
		{"mac store", "macos_universal", "store", []signing.Credential{distribution, installer, profile("macos")}, []string{"-macos-profile", "DIR/macos.provisionprofile"},
			append(slices.Clone(app), "NSGO_APPLE_INSTALLER_CERTIFICATE=DIR/installer.p12", "NSGO_APPLE_INSTALLER_CERTIFICATE_PASSWORD=p12-password")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			setup, err := (&Runner{WorkDir: work}).prepareSigning(t.Context(), Spec{Target: tc.target, Channel: tc.channel, Signing: tc.credentials}, nil, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			defer setup.close()
			dir := filepath.Join(work, "signing")
			clean := func(values []string) (out []string) {
				for _, value := range values {
					out = append(out, strings.ReplaceAll(filepath.ToSlash(value), filepath.ToSlash(dir), "DIR"))
				}
				return out
			}
			if !slices.Equal(clean(setup.args), tc.args) || !slices.Equal(clean(setup.env), tc.env) {
				t.Fatalf("args = %q, env = %q", clean(setup.args), clean(setup.env))
			}
			for _, entry := range setup.env {
				if name, path, _ := strings.Cut(entry, "="); !strings.HasSuffix(name, "_PASSWORD") {
					file, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if _, _, _, err := pkcs12.DecodeChain(file, "p12-password"); err != nil {
						t.Errorf("%s: %v", name, err)
					}
				}
			}
		})
	}
}
