package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

func availableProfiles(ctx context.Context) ([][]byte, error) {
	type profile struct {
		Attributes struct {
			ProfileContent []byte
			ExpirationDate string
		}
	}
	var list struct{ Data []profile }
	// The App Store Connect CLI reads its own authorization from the OS keychain.
	cmd := exec.CommandContext(ctx, "asc", "profiles", "list", "--profile-type", "IOS_APP_STORE", "--profile-state", "ACTIVE", "--paginate", "--output", "json")
	cmd.Dir = os.TempDir()
	data, err := cmd.Output()
	if err != nil || json.Unmarshal(data, &list) != nil {
		return nil, errors.New("authorize App Store Connect for this app")
	}
	slices.SortStableFunc(list.Data, func(a, b profile) int {
		return strings.Compare(b.Attributes.ExpirationDate, a.Attributes.ExpirationDate)
	})
	var files [][]byte
	for _, item := range list.Data {
		files = append(files, item.Attributes.ProfileContent)
	}
	return files, nil
}

func appleSigning(ctx context.Context, p cloudapi.Project) (*cloudapi.AppleSigning, error) {
	files, err := availableProfiles(ctx)
	if err != nil {
		return nil, err
	}
	a, der, err := matchProfiles(p.Profiles, files)
	if err != nil {
		return nil, err
	}
	if filename := os.Getenv("NSGO_APPLE_CERTIFICATE"); filename != "" {
		a.Certificate, err = os.ReadFile(filename)
		a.Password = os.Getenv("NSGO_APPLE_CERTIFICATE_PASSWORD")
	} else {
		a.Password = rand.Text()
		a.Certificate, err = exportIdentity(der, a.Password)
	}
	if err != nil {
		return nil, err
	}
	profiles := map[string]signing.Credential{}
	for name, file := range a.Profiles {
		profiles[name] = signing.Credential{File: file}
	}
	err = signing.MatchDistribution(signing.Credential{File: a.Certificate, Password: a.Password}, profiles, p.Profiles, time.Now())
	return a, err
}

// matchProfiles requires one identity shared by the main app and every extension.
func matchProfiles(bundles map[string]string, files [][]byte) (*cloudapi.AppleSigning, []byte, error) {
	now := time.Now()
	for _, main := range files {
		certs, err := signing.ProfileCertificates(main, bundles["ios"], now)
		if err != nil {
			continue
		}
		for _, der := range certs {
			a := &cloudapi.AppleSigning{Profiles: map[string][]byte{"ios": main}}
			for role, bundle := range bundles {
				if role == "ios" {
					continue
				}
				for _, f := range files {
					allowed, err := signing.ProfileCertificates(f, bundle, now)
					if err == nil && slices.ContainsFunc(allowed, func(c []byte) bool { return bytes.Equal(c, der) }) {
						a.Profiles[role] = f
						break
					}
				}
			}
			if len(a.Profiles) == len(bundles) {
				return a, der, nil
			}
		}
	}
	return nil, nil, errors.New("no shared App Store signing identity for the app and its extensions")
}

func grant(target string) (*cloudapi.StoreGrant, error) {
	read := func(name string) ([]byte, error) {
		v := os.Getenv(name)
		if v == "" {
			return nil, errors.New("authorize the store to publish this app")
		}
		if strings.HasPrefix(v, "{") || strings.HasPrefix(v, "-----BEGIN") {
			return []byte(v), nil
		}
		return os.ReadFile(v)
	}
	if target == "android_arm64" {
		key, err := read("NSGO_PLAY_SERVICE_ACCOUNT")
		return &cloudapi.StoreGrant{Key: key}, err
	}
	key, err := read("NSGO_APP_STORE_KEY")
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(map[string]string{"key": string(key), "issuer_id": os.Getenv("NSGO_APP_STORE_ISSUER"), "key_id": os.Getenv("NSGO_APP_STORE_KEY_ID")})
	if err != nil {
		return nil, err
	}
	return &cloudapi.StoreGrant{Key: data, Locale: "en-US", Notes: "Version {version}"}, nil
}

func androidSigning() (*cloudapi.UploadKey, error) {
	path := os.Getenv("NSGO_KEYSTORE")
	if path == "" {
		return nil, errors.New("authorize the Google Play upload identity for this app")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return &cloudapi.UploadKey{File: data, Password: os.Getenv("NSGO_KEYSTORE_PASSWORD"), Alias: os.Getenv("NSGO_KEY_ALIAS"), KeyPassword: os.Getenv("NSGO_KEY_PASSWORD")}, nil
}
