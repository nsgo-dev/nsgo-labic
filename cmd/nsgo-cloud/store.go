package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
)

type ascIdentity struct {
	ID     string `json:"key_id"`
	Issuer string `json:"issuer_id"`
	File   string `json:"private_key_path"`
}

var errASC = errors.New("authorize a single App Store Connect key for this app")

func selectASCKey(id string, primary ascIdentity, entries []ascIdentity) (ascIdentity, error) {
	if len(entries) > 1 || id == "" {
		return ascIdentity{}, errASC
	}
	if len(entries) == 1 {
		if primary != (ascIdentity{}) && primary != entries[0] {
			return ascIdentity{}, errASC
		}
		primary = entries[0]
	}
	if primary.ID != id || primary.Issuer == "" || !filepath.IsAbs(primary.File) || filepath.Ext(primary.File) != ".p8" {
		return ascIdentity{}, errASC
	}
	return primary, nil
}

func ascRead(ctx context.Context, dst any, args ...string) error {
	cmd := exec.CommandContext(ctx, "asc", append(args, "--output", "json")...)
	cmd.Dir = os.TempDir()
	raw, err := cmd.Output()
	if err != nil || json.Unmarshal(raw, dst) != nil {
		return errASC
	}
	return nil
}

func authorizedApp(ctx context.Context, bundle string) (string, error) {
	var listing struct {
		Data []struct {
			Attributes struct{ BundleID, PrimaryLocale string }
		}
	}
	if ascRead(ctx, &listing, "apps", "list", "--bundle-id", bundle) != nil || len(listing.Data) != 1 || listing.Data[0].Attributes.BundleID != bundle || listing.Data[0].Attributes.PrimaryLocale == "" {
		return "", errors.New("App Store Connect did not authorize this app")
	}
	return listing.Data[0].Attributes.PrimaryLocale, nil
}

// Authorize the transfer separately from signing. The distribution identity cannot submit a version to review.
func authorizeStore(ctx context.Context, bundle string) (*cloudapi.StoreGrant, error) {
	id, err := defaultASCIdentity(ctx)
	if err != nil {
		return nil, err
	}
	locale, err := authorizedApp(ctx, bundle)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "Allow NSGo Cloud to store your App Store Connect key and submit %s on version tags? The key may also grant access to other apps on your team. [y/N] ", bundle)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil || !strings.EqualFold(strings.TrimSpace(line), "y") {
		return nil, errors.New("store authorization cancelled")
	}
	return keychainGrant(ctx, id, locale)
}

func defaultASCIdentity(ctx context.Context) (string, error) {
	var status struct {
		EnvironmentCredentialsProvided bool
		StorageBackend                 string
		Credentials                    []struct {
			KeyID     string
			IsDefault bool
		}
	}
	if ascRead(ctx, &status, "auth", "status") != nil || status.EnvironmentCredentialsProvided || status.StorageBackend != "System Keychain" || len(status.Credentials) != 1 || !status.Credentials[0].IsDefault {
		return "", errASC
	}
	return status.Credentials[0].KeyID, nil
}

func keychainGrant(ctx context.Context, id, locale string) (*cloudapi.StoreGrant, error) {
	dir, err := os.MkdirTemp("", "nsgo-asc-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "config.json")
	var receipt json.RawMessage
	if ascRead(ctx, &receipt, "auth", "export-to-config", "--confirm", "--config", file, "--private-key-dir", dir) != nil {
		return nil, errASC
	}
	raw, err := os.ReadFile(file)
	var config struct {
		ascIdentity
		Keys []ascIdentity `json:"keys"`
	}
	if err != nil || json.Unmarshal(raw, &config) != nil {
		return nil, errASC
	}
	identity, err := selectASCKey(id, config.ascIdentity, config.Keys)
	if err != nil || filepath.Dir(identity.File) != dir {
		return nil, errASC
	}
	info, err := os.Lstat(identity.File)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16384 {
		return nil, errASC
	}
	key, err := os.ReadFile(identity.File)
	if err != nil {
		return nil, errASC
	}
	return storeGrant(identity.ID, identity.Issuer, key, locale)
}

func storeGrant(id, issuer string, key []byte, locale string) (*cloudapi.StoreGrant, error) {
	raw, err := json.Marshal(map[string]string{"key": string(key), "issuer_id": issuer, "key_id": id})
	if err != nil {
		return nil, err
	}
	data, err := publish.NormalizeKey("ios", raw)
	if err != nil {
		return nil, err
	}
	return &cloudapi.StoreGrant{Key: data, Locale: locale, Notes: "Version {version}"}, nil
}
