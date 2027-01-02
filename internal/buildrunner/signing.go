package buildrunner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

// signSetup is what one build needs to sign its packages.
type signSetup struct {
	args []string
	env  []string
	// fetchProfiles asks for "nsgo sign" with fetchEnv before the build.
	fetchProfiles bool
	fetchEnv      []string
	cleanup       func()
}

func (s *signSetup) close() {
	if s.cleanup != nil {
		s.cleanup()
	}
}

// prepareSigning writes the credentials outside the source, so a build cannot
// package them by accident, and returns how nsgo finds them. The files are
// deleted with the work directory.
func (r *Runner) prepareSigning(ctx context.Context, spec Spec, env []string, logs io.Writer) (*signSetup, error) {
	setup := &signSetup{}
	target := signing.AppleTarget(spec.Target)
	if target == "macos" && spec.Channel != signing.ChannelStore &&
		!slices.ContainsFunc(spec.Signing, func(c signing.Credential) bool {
			return c.Kind == signing.AppleCertificate && c.Name == signing.DeveloperID
		}) {
		// nsgo leaves the app unsigned without this. The identity and the notary profile in nsgo.yaml belong to a keychain that this machine does not have, and nsgo refuses to notarize an ad hoc signature.
		fmt.Fprintln(logs, "No Developer ID certificate: the app gets an ad hoc signature")
		setup.args = append(setup.args, "-sign", "-", "-notarize", "")
	}
	var variables []string
	for _, secret := range spec.Secrets {
		if secret.Kind == SecretEnv {
			variables = append(variables, secret.Name)
		}
	}
	certificate := slices.ContainsFunc(spec.Signing, func(c signing.Credential) bool { return c.Kind == signing.WindowsCertificate })
	if !certificate && signing.UsesAzure(variables, spec.Target, spec.Channel) {
		fmt.Fprintln(logs, "Using Azure Artifact Signing")
		setup.args = append(setup.args, "-sign-command", "nsgo-cloud-sign %1")
	}
	if len(spec.Signing) == 0 {
		return setup, nil
	}
	dir := filepath.Join(r.WorkDir, "signing")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return setup, err
	}
	write := func(name string, data []byte) (string, error) {
		path := filepath.Join(dir, name)
		return path, os.WriteFile(path, data, 0o600)
	}
	var (
		certificates []signing.Credential
		apiKey       *signing.Credential
		apiKeyPath   string
		developerID  string
		hasProfile   bool
	)
	for _, c := range spec.Signing {
		switch c.Kind {
		case signing.AppleCertificate:
			certificates = append(certificates, c)
			if c.Name == signing.DeveloperID {
				developerID = c.Identity
			}
		case signing.AppleProfile:
			role, ok := signing.LookupProfile(c.Name)
			if !ok {
				return setup, fmt.Errorf("unknown profile %q", c.Name)
			}
			extension := ".mobileprovision"
			if role.Target == "macos" {
				extension = ".provisionprofile"
			}
			path, err := write(c.Name+extension, c.File)
			if err != nil {
				return setup, err
			}
			setup.args = append(setup.args, role.Flag, path)
			hasProfile = hasProfile || role.ID == target
		case signing.AppleAPIKey:
			path, err := write("AuthKey_"+c.KeyID+".p8", c.File)
			if err != nil {
				return setup, err
			}
			apiKey, apiKeyPath = &c, path
		case signing.WindowsCertificate:
			path, err := write("windows.pfx", c.File)
			if err != nil {
				return setup, err
			}
			setup.args = append(setup.args, "-certificate", path)
			setup.env = append(setup.env, "NSGO_CERTIFICATE_PASSWORD="+c.Password)
		case signing.AndroidKeystore:
			path, err := write("android.keystore", c.File)
			if err != nil {
				return setup, err
			}
			setup.args = append(setup.args, "-keystore", path)
			if c.Alias != "" {
				setup.args = append(setup.args, "-key-alias", c.Alias)
			}
			setup.env = append(setup.env, "NSGO_KEYSTORE_PASSWORD="+c.Password)
			if c.KeyPassword != "" {
				setup.env = append(setup.env, "NSGO_KEY_PASSWORD="+c.KeyPassword)
			}
		default:
			return setup, fmt.Errorf("unknown credential %q", c.Kind)
		}
		fmt.Fprintf(logs, "Using signing credential: %s %s\n", c.Kind, c.Name)
	}
	if len(certificates) == 0 {
		return setup, nil
	}
	files := map[string]string{}
	for _, c := range certificates {
		file, err := signing.KeychainFile(c)
		if err != nil {
			return setup, errors.New("an Apple certificate could not be read")
		}
		if files[c.Name], err = write(c.Name+".p12", file); err != nil {
			return setup, err
		}
	}
	if r.Security != "" {
		if err := r.openKeychain(ctx, setup, dir, certificates, files, env); err != nil {
			return setup, err
		}
	} else {
		setup.env = append(setup.env, certificateEnv(certificates, files)...)
	}
	if developerID != "" {
		setup.args = append(setup.args, "-sign", developerID)
	}
	if apiKey == nil {
		return setup, nil
	}
	if developerID != "" {
		setup.env = append(setup.env, "NSGO_NOTARY_KEY="+apiKeyPath, "NSGO_NOTARY_KEY_ID="+apiKey.KeyID, "NSGO_NOTARY_ISSUER="+apiKey.Issuer)
		return setup, nil
	}
	// Without a certificate that Apple knows, nsgo sign would create one in the
	// customer's account and leave its key on this machine.
	hasInstaller := slices.ContainsFunc(certificates, func(c signing.Credential) bool { return c.Name == signing.Installer })
	if !hasProfile && (target != "macos" || hasInstaller) {
		setup.fetchProfiles = true
		setup.fetchEnv = []string{"NSGO_APP_STORE_KEY=" + apiKeyPath, "NSGO_APP_STORE_KEY_ID=" + apiKey.KeyID, "NSGO_APP_STORE_ISSUER=" + apiKey.Issuer}
		setup.fetchEnv = append(setup.fetchEnv, certificateEnv(certificates, files)...)
	}
	return setup, nil
}

// certificateEnv tells nsgo where the files of the certificates are, by their names.
func certificateEnv(certificates []signing.Credential, files map[string]string) (env []string) {
	for _, c := range certificates {
		name := "NSGO_APPLE_CERTIFICATE"
		if c.Name == signing.Installer {
			name = "NSGO_APPLE_INSTALLER_CERTIFICATE"
		}
		env = append(env, name+"="+files[c.Name], name+"_PASSWORD="+c.Password)
	}
	return env
}

// openKeychain puts the certificates into a new keychain that only this build
// uses. The keychain is deleted after the build.
func (r *Runner) openKeychain(ctx context.Context, setup *signSetup, dir string, certificates []signing.Credential, files map[string]string, env []string) error {
	home := ""
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = value
		}
	}
	// The list of keychains to search is kept in the home directory.
	if err := os.MkdirAll(filepath.Join(home, "Library", "Preferences"), 0o700); err != nil {
		return err
	}
	security := func(ctx context.Context, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, r.Security, args...)
		cmd.Env = env
		cmd.WaitDelay = 10 * time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			// The arguments hold passwords, so only the step is named.
			return "", fmt.Errorf("prepare the keychain: security %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return string(out), nil
	}
	password, keychain := rand.Text(), filepath.Join(dir, "build.keychain-db")
	setup.cleanup = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = security(ctx, "delete-keychain", keychain)
	}
	searched, err := security(ctx, "list-keychains", "-d", "user")
	if err != nil {
		return err
	}
	list := []string{"list-keychains", "-d", "user", "-s", keychain}
	for _, line := range strings.Split(searched, "\n") {
		if path := strings.Trim(strings.TrimSpace(line), `"`); path != "" {
			list = append(list, path)
		}
	}
	steps := [][]string{
		{"create-keychain", "-p", password, keychain},
		// Without this the keychain locks itself after five minutes.
		{"set-keychain-settings", keychain},
		{"unlock-keychain", "-p", password, keychain},
	}
	for _, c := range certificates {
		steps = append(steps, []string{"import", files[c.Name], "-k", keychain, "-f", "pkcs12", "-P", c.Password, "-T", "/usr/bin/codesign", "-T", "/usr/bin/productbuild"})
	}
	// The partition list lets Apple's tools use the keys without a prompt.
	steps = append(steps, []string{"set-key-partition-list", "-S", "apple-tool:,apple:", "-s", "-k", password, keychain}, list)
	for _, step := range steps {
		if _, err := security(ctx, step...); err != nil {
			return err
		}
	}
	return nil
}
