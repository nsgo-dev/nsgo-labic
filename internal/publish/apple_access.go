package publish

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CheckAppleAccess verifies the exact bundle with nsgo publish before saving a grant.
func CheckAppleAccess(ctx context.Context, tool, bundle string, key json.RawMessage) error {
	dir, err := os.MkdirTemp("", "nsgo-apple-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	manifest, err := json.Marshal(map[string]string{"name": "CloudRelease", "id": bundle})
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(dir, "nsgo.yaml"), manifest, 0600); err != nil {
		return err
	}
	p := submission{dir: dir}
	if err = p.appleCredentials(key); err != nil {
		return err
	}
	var result struct {
		AppStore struct{ App struct{ BundleID, ID string } }
	}
	if p.run(ctx, tool, &result, "status", "-store", "appstore", "-platform", "ios", "-json") != nil || result.AppStore.App.BundleID != bundle || result.AppStore.App.ID == "" {
		return errors.New("nsgo publish did not confirm access to this App Store app")
	}
	return nil
}

// SigningProfiles reads active distribution profiles only. Keep all requests on the Apple API origin even when paging.
func SigningProfiles(ctx context.Context, key json.RawMessage) ([][]byte, error) {
	client, err := newAppleClient(key)
	if err != nil {
		return nil, err
	}
	type profile struct {
		Attributes struct {
			ProfileContent []byte
			ExpirationDate string
		}
	}
	q := url.Values{"filter[profileType]": {"IOS_APP_STORE"}, "filter[profileState]": {"ACTIVE"}, "fields[profiles]": {"profileContent,expirationDate"}, "limit": {"20"}}
	var all []profile
	seen := map[string]bool{}
	for {
		var page struct {
			Data  []profile
			Links struct{ Next string }
		}
		if err = client.get(ctx, "profiles", q, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		if page.Links.Next == "" {
			break
		}
		next, err := url.Parse(page.Links.Next)
		if err != nil {
			return nil, errReceipt
		}
		cursor := next.Query().Get("cursor")
		if cursor == "" || seen[cursor] || len(seen) >= 500 {
			return nil, errReceipt
		}
		seen[cursor] = true
		q.Set("cursor", cursor)
	}
	slices.SortStableFunc(all, func(a, b profile) int {
		return strings.Compare(b.Attributes.ExpirationDate, a.Attributes.ExpirationDate)
	})
	files := make([][]byte, 0, len(all))
	for _, item := range all {
		if len(item.Attributes.ProfileContent) > 0 {
			files = append(files, item.Attributes.ProfileContent)
		}
	}
	return files, nil
}
