package publish

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

type reviewAsset struct {
	ID         string
	Attributes struct {
		FileSize                     int64
		FileName, SourceFileChecksum string
		AssetDeliveryState           struct{ State string }
		UploadOperations             []cloudapi.VideoPart
	}
}

func fileName(v cloudapi.ReviewVideo) (string, error) {
	digest, err := hex.DecodeString(v.Checksum)
	if err != nil || len(digest) != 16 || v.Checksum != strings.ToLower(v.Checksum) || v.Size <= 0 || v.Size > 1<<31-1 || v.Extension != ".mp4" && v.Extension != ".mov" {
		return "", errReceipt
	}
	return "review-" + v.Checksum + v.Extension, nil
}

// matchVideo reuses a completed asset by Apple's checksum, even if it was uploaded outside Cloud.
func matchVideo(assets []reviewAsset, v cloudapi.ReviewVideo) (reviewAsset, error) {
	name, err := fileName(v)
	if err != nil {
		return reviewAsset{}, err
	}
	var found reviewAsset
	for _, item := range assets {
		a := item.Attributes
		if a.FileName != name && !(a.AssetDeliveryState.State == "COMPLETE" && strings.EqualFold(a.SourceFileChecksum, v.Checksum)) {
			continue
		}
		if item.ID == "" || a.FileSize != v.Size || found.ID != "" || a.SourceFileChecksum != "" && !strings.EqualFold(a.SourceFileChecksum, v.Checksum) {
			return reviewAsset{}, errReceipt
		}
		if a.AssetDeliveryState.State == "COMPLETE" && a.SourceFileChecksum == "" {
			return reviewAsset{}, errReceipt
		}
		found = item
	}
	return found, nil
}

func (c appleClient) video(ctx context.Context, detail string, v cloudapi.ReviewVideo) (cloudapi.VideoTransfer, error) {
	var out cloudapi.VideoTransfer
	name, err := fileName(v)
	if err != nil || detail == "" {
		return out, errReceipt
	}
	var list struct {
		Data  []reviewAsset
		Links struct{ Next string }
	}
	err = c.get(ctx, "appStoreReviewDetails/"+url.PathEscape(detail)+"/appStoreReviewAttachments", url.Values{"limit": {"200"}}, &list)
	if err != nil || list.Links.Next != "" {
		return out, errReceipt
	}
	item, err := matchVideo(list.Data, v)
	if err != nil {
		return out, err
	}
	if item.ID == "" {
		if v.Phase != "prepare" {
			return out, errReceipt
		}
		data := map[string]any{"type": "appStoreReviewAttachments", "attributes": map[string]any{"fileName": name, "fileSize": v.Size}, "relationships": map[string]any{"appStoreReviewDetail": map[string]any{"data": map[string]string{"type": "appStoreReviewDetails", "id": detail}}}}
		raw, err := json.Marshal(map[string]any{"data": data})
		if err != nil {
			return out, err
		}
		var created struct{ Data reviewAsset }
		if err = c.request(ctx, http.MethodPost, "appStoreReviewAttachments", bytes.NewReader(raw), &created); err != nil {
			return out, err
		}
		item, err = matchVideo([]reviewAsset{created.Data}, v)
		if err != nil || item.ID == "" {
			return out, errReceipt
		}
	}
	out.State = item.Attributes.AssetDeliveryState.State
	switch out.State {
	case "COMPLETE", "UPLOAD_COMPLETE":
	case "AWAITING_UPLOAD":
		switch v.Phase {
		case "prepare":
			out.Operations = item.Attributes.UploadOperations
			if len(out.Operations) == 0 {
				return out, errReceipt
			}
		case "finish":
			if _, err = c.patch(ctx, "appStoreReviewAttachments", item.ID, map[string]any{"uploaded": true, "sourceFileChecksum": v.Checksum}); err != nil {
				return out, err
			}
			// Confirmation is always a fresh read of the version's own list.
			out.State = "UPLOAD_COMPLETE"
		default:
			return out, errReceipt
		}
	default:
		return out, errReceipt
	}
	return out, nil
}
