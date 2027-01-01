package signing

import (
	"bytes"
	"errors"
	"strings"
	"time"

	"github.com/smallstep/pkcs7"
	"howett.net/plist"
)

// ProfileCertificates returns the signing certificates of a matching App Store profile.
func ProfileCertificates(data []byte, bundle string, now time.Time) ([][]byte, error) {
	invalid := errors.New("no current App Store profile for this app")
	message, err := pkcs7.Parse(data)
	if err != nil || len(message.Signers) == 0 || message.Verify() != nil {
		return nil, invalid
	}
	var p struct {
		ExpirationDate        time.Time
		DeveloperCertificates [][]byte
		ProvisionedDevices    []string
		ProvisionsAllDevices  bool
		Entitlements          struct {
			ID    string `plist:"application-identifier"`
			Debug bool   `plist:"get-task-allow"`
		}
	}
	if _, err = plist.Unmarshal(message.Content, &p); err != nil {
		return nil, invalid
	}
	_, id, ok := strings.Cut(p.Entitlements.ID, ".")
	if !ok || id != bundle || p.Entitlements.Debug || p.ProvisionsAllDevices || p.ProvisionedDevices != nil || !p.ExpirationDate.After(now) || len(p.DeveloperCertificates) == 0 {
		return nil, invalid
	}
	return p.DeveloperCertificates, nil
}

func MatchDistribution(cert Credential, profiles map[string]Credential, bundles map[string]string, now time.Time) error {
	leaf, err := openPKCS12(cert)
	if err != nil {
		return err
	}
	for role, bundle := range bundles {
		allowed, err := ProfileCertificates(profiles[role].File, bundle, now)
		if err != nil {
			return err
		}
		match := false
		for _, der := range allowed {
			if bytes.Equal(der, leaf.Raw) {
				match = true
				break
			}
		}
		if !match {
			return errors.New("distribution identity does not match the app")
		}
	}
	return nil
}
