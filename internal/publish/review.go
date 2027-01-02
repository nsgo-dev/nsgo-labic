package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2/google"
	android "google.golang.org/api/androidpublisher/v3"
	"google.golang.org/api/option"
)

var errReceipt = errors.New("store did not confirm the release identity")

type appleResource struct {
	ID, Type      string
	Attributes    struct{ BundleID, Version, VersionString, Platform, AppVersionState, AppStoreState, ReleaseType, State, Notes string }
	Relationships struct {
		Build, AppStoreVersion struct{ Data struct{ ID string } }
	}
}

type appleList struct {
	Data, Included []appleResource
	AppID          string `json:"-"`
}

type appleClient struct{ token string }
type appleItem struct{ Data appleResource }

func (c appleClient) patch(ctx context.Context, resource, id string, attrs map[string]any) (appleResource, error) {
	var result appleItem
	if id == "" {
		return result.Data, errReceipt
	}
	raw, err := json.Marshal(map[string]any{"data": map[string]any{"type": resource, "id": id, "attributes": attrs}})
	if err != nil {
		return result.Data, err
	}
	err = c.request(ctx, http.MethodPatch, resource+"/"+url.PathEscape(id), bytes.NewReader(raw), &result)
	if err != nil || result.Data.ID != id || result.Data.Type != resource {
		return appleResource{}, errReceipt
	}
	return result.Data, nil
}

func newAppleClient(raw []byte) (appleClient, error) {
	var k struct {
		ID     string `json:"key_id"`
		Issuer string `json:"issuer_id"`
		Key    string
	}
	if json.Unmarshal(raw, &k) != nil || k.ID == "" || k.Issuer == "" {
		return appleClient{}, errReceipt
	}
	key, err := jwt.ParseECPrivateKeyFromPEM([]byte(k.Key))
	if err != nil {
		return appleClient{}, errReceipt
	}
	now := time.Now()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"iss": k.Issuer, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "aud": "appstoreconnect-v1"})
	token.Header["kid"] = k.ID
	signed, err := token.SignedString(key)
	return appleClient{signed}, err
}

func (c appleClient) get(ctx context.Context, path string, query url.Values, dst any) error {
	return c.request(ctx, http.MethodGet, path+"?"+query.Encode(), nil, dst)
}
func (c appleClient) request(ctx context.Context, method, path string, body io.Reader, dst any) error {
	req, err := http.NewRequestWithContext(ctx, method, "https://api.appstoreconnect.apple.com/v1/"+path, body)
	if err != nil {
		return errReceipt
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := publisherHTTP.Do(req)
	if err != nil {
		return errors.New("App Store Connect unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && !(method == http.MethodPost && resp.StatusCode == http.StatusCreated) {
		return fmt.Errorf("App Store Connect returned HTTP %d", resp.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(dst) != nil {
		return errReceipt
	}
	return nil
}

func (c appleClient) version(ctx context.Context, bundle, version string) (appleList, error) {
	var apps, versions appleList
	err := c.get(ctx, "apps", url.Values{"filter[bundleId]": {bundle}, "fields[apps]": {"bundleId"}, "limit": {"2"}}, &apps)
	if err != nil {
		return versions, err
	}
	if len(apps.Data) != 1 || apps.Data[0].Attributes.BundleID != bundle || apps.Data[0].ID == "" {
		return versions, errReceipt
	}
	err = c.get(ctx, "apps/"+url.PathEscape(apps.Data[0].ID)+"/appStoreVersions", url.Values{"filter[platform]": {"IOS"}, "filter[versionString]": {version}, "include": {"build"}, "fields[builds]": {"version"}, "limit": {"2"}}, &versions)
	versions.AppID = apps.Data[0].ID
	return versions, err
}

func matchesBuild(list appleList, version, number string) bool {
	if len(list.Data) != 1 || number == "" {
		return false
	}
	v := list.Data[0]
	if v.Type != "appStoreVersions" || v.Attributes.VersionString != version || v.Attributes.Platform != "IOS" || v.Relationships.Build.Data.ID == "" {
		return false
	}
	found := false
	for _, b := range list.Included {
		if b.ID != v.Relationships.Build.Data.ID || b.Type != "builds" {
			continue
		}
		if found || b.Attributes.Version != number {
			return false
		}
		found = true
	}
	if !found {
		return false
	}
	return true
}
func appleReview(list appleList, version, number string) string {
	if !matchesBuild(list, version, number) {
		return ""
	}
	v := list.Data[0]
	state := v.Attributes.AppVersionState
	if state == "" {
		state = v.Attributes.AppStoreState
	}
	switch state {
	case "WAITING_FOR_REVIEW":
		return "waiting_for_review"
	case "IN_REVIEW":
		return "in_review"
	case "METADATA_REJECTED", "REJECTED", "INVALID_BINARY":
		return "rejected"
	case "WAITING_FOR_EXPORT_COMPLIANCE", "DEVELOPER_REJECTED":
		return "action_required"
	case "ACCEPTED", "PENDING_APPLE_RELEASE", "PROCESSING_FOR_APP_STORE", "PROCESSING_FOR_DISTRIBUTION":
		return "releasing"
	case "PENDING_DEVELOPER_RELEASE":
		return "awaiting_release"
	case "READY_FOR_DISTRIBUTION", "READY_FOR_SALE":
		return "released"
	case "REPLACED_WITH_NEW_VERSION":
		return "superseded"
	}
	return ""
}

// Play exposes a release name and version codes but no artifact hashes in its read-only track summaries.
func playName(version, digest string) string {
	return version + " (" + digest[:min(16, len(digest))] + ")"
}

func playReview(releases []*android.ReleaseSummary, name string) string {
	var match *android.ReleaseSummary
	for _, r := range releases {
		if r == nil || r.Track != "production" || r.ReleaseName != name || name == "" {
			continue
		}
		if match != nil || len(r.ActiveArtifacts) == 0 {
			return ""
		}
		match = r
	}
	if match == nil {
		return ""
	}
	switch strings.TrimPrefix(match.ReleaseLifecycleState, "RELEASE_LIFECYCLE_STATE_") {
	case "QUEUED":
		return "waiting_for_review"
	case "IN_REVIEW":
		return "in_review"
	case "APPROVED_NOT_PUBLISHED":
		return "awaiting_release"
	case "NOT_APPROVED":
		return "rejected"
	case "PUBLISHED":
		return "released"
	case "NOT_SENT_FOR_REVIEW", "DRAFT":
		return "action_required"
	}
	return ""
}

// Review reads the store without opening a Play edit or submitting a binary.
func Review(ctx context.Context, target, app, version, identity string, auth Authorization) (string, error) {
	raw, err := NormalizeKey(target, auth.Key)
	if err != nil || identity == "" || app == "" || strings.ContainsAny(app, "/?#") {
		return "", errReceipt
	}
	if target == "ios" {
		c, err := newAppleClient(raw)
		if err != nil {
			return "", err
		}
		versions, err := c.version(ctx, app, version)
		if err != nil {
			return "", err
		}
		return appleReview(versions, version, identity), nil
	}
	conf, err := google.JWTConfigFromJSON(raw, android.AndroidpublisherScope)
	if err != nil {
		return "", errReceipt
	}
	service, err := android.NewService(ctx, option.WithTokenSource(conf.TokenSource(ctx)))
	if err != nil {
		return "", errReceipt
	}
	result, err := service.Applications.Tracks.Releases.List("applications/" + app + "/tracks/production").Context(ctx).Do()
	if err != nil {
		return "", errors.New("Play did not return production releases")
	}
	return playReview(result.Releases, playName(version, identity)), nil
}
