package publish

import (
	"strings"
	"testing"

	android "google.golang.org/api/androidpublisher/v3"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestAppleReviewIdentity(t *testing.T) {
	var versions appleList
	var v, b appleResource
	v.ID = "ios"
	v.Type = "appStoreVersions"
	v.Attributes.Platform = "IOS"
	v.Attributes.VersionString = "1.0.0"
	v.Attributes.AppVersionState = "WAITING_FOR_REVIEW"
	b.ID = "correct"
	b.Type = "builds"
	b.Attributes.Version = "7"
	v.Relationships.Build.Data.ID = b.ID
	versions.Data = []appleResource{v}
	versions.Included = []appleResource{b}
	for state, want := range map[string]string{"WAITING_FOR_REVIEW": "waiting_for_review", "IN_REVIEW": "in_review", "REJECTED": "rejected", "METADATA_REJECTED": "rejected", "READY_FOR_DISTRIBUTION": "released", "PENDING_DEVELOPER_RELEASE": "awaiting_release", "NEW_UNKNOWN_STATE": ""} {
		versions.Data[0].Attributes.AppVersionState = state
		if got := appleReview(versions, "1.0.0", "7"); got != want {
			t.Fatalf("%s -> %q", state, got)
		}
	}
	versions.Data[0] = v
	if appleReview(versions, "1.0.0", "6") != "" || appleReview(versions, "1.0.1", "7") != "" {
		t.Fatal("mismatched version")
	}
	versions.Included[0].ID = "other"
	if appleReview(versions, "1.0.0", "7") != "" {
		t.Fatal("unrelated build")
	}
	versions.Included[0] = b
	versions.Data = append(versions.Data, v)
	if appleReview(versions, "1.0.0", "7") != "" {
		t.Fatal("ambiguous version")
	}
}

func TestPlayReviewIdentity(t *testing.T) {
	r := &android.ReleaseSummary{ReleaseName: "1.2.3 (abc)", Track: "production", ActiveArtifacts: []*android.ArtifactSummary{{VersionCode: 42}}}
	for state, want := range map[string]string{"IN_REVIEW": "in_review", "APPROVED_NOT_PUBLISHED": "awaiting_release", "NOT_APPROVED": "rejected", "PUBLISHED": "released", "NOT_SENT_FOR_REVIEW": "action_required", "QUEUED": "waiting_for_review", "UNKNOWN": ""} {
		r.ReleaseLifecycleState = "RELEASE_LIFECYCLE_STATE_" + state
		if got := playReview([]*android.ReleaseSummary{r}, r.ReleaseName); got != want {
			t.Fatalf("%s -> %q", state, got)
		}
	}
	r.ReleaseLifecycleState = "RELEASE_LIFECYCLE_STATE_PUBLISHED"
	if playReview([]*android.ReleaseSummary{r}, "other") != "" || playReview([]*android.ReleaseSummary{r, r}, r.ReleaseName) != "" {
		t.Fatal("unrelated or ambiguous track entry")
	}
	r.Track = "internal"
	if playReview([]*android.ReleaseSummary{r}, r.ReleaseName) != "" {
		t.Fatal("wrong track")
	}
}

func TestCorrectionRequiresSingleRejectedVersion(t *testing.T) {
	var item appleResource
	item.ID = "item"
	item.Type = "reviewSubmissionItems"
	item.Attributes.State = "REJECTED"
	item.Relationships.AppStoreVersion.Data.ID = "selected"
	list := appleList{Data: []appleResource{item}}
	if _, err := correctionItem(list, "selected"); err != nil {
		t.Fatal(err)
	}
	if _, err := correctionItem(list, "other"); err == nil {
		t.Fatal("accepted another version")
	}
	if _, err := correctionItem(appleList{Data: []appleResource{item, item}}, "selected"); err == nil {
		t.Fatal("ambiguous submission")
	}
	list.Data[0].Attributes.State = "ACCEPTED"
	if _, err := correctionItem(list, "selected"); err == nil {
		t.Fatal("accepted item may not be resolved")
	}
}

func TestVideoReceipt(t *testing.T) {
	v := cloudapi.ReviewVideo{Extension: ".mp4", Size: 24, Checksum: strings.Repeat("a", 32)}
	var a reviewAsset
	a.ID = "attached"
	a.Attributes.FileName = "previous.mov"
	a.Attributes.FileSize = v.Size
	a.Attributes.SourceFileChecksum = v.Checksum
	a.Attributes.AssetDeliveryState.State = "COMPLETE"
	if existing, e := matchVideo([]reviewAsset{a}, v); e != nil || existing.ID != a.ID {
		t.Fatal("lost an already uploaded review attachment", e)
	}
	a.Attributes.FileName, _ = fileName(v)
	a.Attributes.SourceFileChecksum = ""
	if _, e := matchVideo([]reviewAsset{a}, v); e == nil {
		t.Fatal("missing checksum")
	}
	a.Attributes.SourceFileChecksum = strings.Repeat("b", 32)
	if _, e := matchVideo([]reviewAsset{a}, v); e == nil {
		t.Fatal("checksum mismatch")
	}
	a.Attributes.AssetDeliveryState.State = "AWAITING_UPLOAD"
	a.Attributes.SourceFileChecksum = ""
	if _, e := matchVideo([]reviewAsset{a, a}, v); e == nil {
		t.Fatal("ambiguous upload")
	}
}
