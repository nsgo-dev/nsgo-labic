package publish

import (
	"context"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func correctionItem(items appleList, versionID string) (appleResource, error) {
	if len(items.Data) != 1 || versionID == "" {
		return appleResource{}, errReceipt
	}
	item := items.Data[0]
	if item.ID == "" || item.Type != "reviewSubmissionItems" || item.Relationships.AppStoreVersion.Data.ID != versionID || item.Attributes.State != "REJECTED" && item.Attributes.State != "READY_FOR_REVIEW" {
		return appleResource{}, errReceipt
	}
	return item, nil
}

// CorrectReview updates only the review notes of the exact selected binary. Never replace the build or create a new submission on a partial failure.
func CorrectReview(ctx context.Context, auth Authorization, app, version, number string, request cloudapi.ReviewCorrection, transfer *cloudapi.VideoTransfer) (string, error) {
	notes := request.Notes
	if strings.TrimSpace(notes) == "" || utf8.RuneCountInString(notes) > 4000 {
		return "", errReceipt
	}
	c, err := newAppleClient(auth.Key)
	if err != nil {
		return "", err
	}
	list, err := c.version(ctx, app, version)
	if err != nil {
		return "", err
	}
	if len(list.Data) != 1 {
		return "", errReceipt
	}
	v := list.Data[0]
	if v.ID == "" || v.Attributes.ReleaseType != "AFTER_APPROVAL" || !matchesBuild(list, version, number) {
		return "", errReceipt
	}
	state := v.Attributes.AppVersionState
	if state != "REJECTED" && state != "METADATA_REJECTED" && state != "READY_FOR_REVIEW" && state != "PREPARE_FOR_SUBMISSION" {
		return "", errReceipt
	}
	var subs, items appleList
	if err = c.get(ctx, "apps/"+url.PathEscape(list.AppID)+"/reviewSubmissions", url.Values{"filter[platform]": {"IOS"}, "filter[state]": {"UNRESOLVED_ISSUES"}, "limit": {"2"}}, &subs); err != nil || len(subs.Data) != 1 {
		return "", errReceipt
	}
	sub := subs.Data[0]
	if sub.ID == "" || sub.Attributes.State != "UNRESOLVED_ISSUES" || sub.Attributes.Platform != "IOS" {
		return "", errReceipt
	}
	if err = c.get(ctx, "reviewSubmissions/"+url.PathEscape(sub.ID)+"/items", url.Values{"include": {"appStoreVersion"}, "limit": {"2"}}, &items); err != nil {
		return "", err
	}
	item, err := correctionItem(items, v.ID)
	if err != nil {
		return "", err
	}
	var detail appleItem
	if err = c.get(ctx, "appStoreVersions/"+url.PathEscape(v.ID)+"/appStoreReviewDetail", url.Values{"fields[appStoreReviewDetails]": {"notes"}}, &detail); err != nil || detail.Data.ID == "" {
		return "", errReceipt
	}
	if request.Video != nil {
		result, err := c.video(ctx, detail.Data.ID, *request.Video)
		if err != nil {
			return "", err
		}
		if request.Video.Phase != "" {
			*transfer = result
			return "", nil
		}
		if result.State != "COMPLETE" {
			return "", errReceipt
		}
	}
	if detail.Data.Attributes.Notes != notes {
		updated, err := c.patch(ctx, "appStoreReviewDetails", detail.Data.ID, map[string]any{"notes": notes})
		if err != nil || updated.Attributes.Notes != notes {
			return "", errReceipt
		}
	}
	if item.Attributes.State == "REJECTED" {
		resolved, err := c.patch(ctx, "reviewSubmissionItems", item.ID, map[string]any{"resolved": true})
		if err != nil || resolved.Attributes.State != "READY_FOR_REVIEW" {
			return "", errReceipt
		}
	}
	current, err := c.version(ctx, app, version)
	if err != nil || !matchesBuild(current, version, number) || current.Data[0].ID != v.ID || current.Data[0].Attributes.ReleaseType != "AFTER_APPROVAL" || current.Data[0].Attributes.AppVersionState != "READY_FOR_REVIEW" {
		return "", errReceipt
	}
	sent, err := c.patch(ctx, "reviewSubmissions", sub.ID, map[string]any{"submitted": true})
	if err != nil {
		return "", err
	}
	switch sent.Attributes.State {
	case "WAITING_FOR_REVIEW":
		return "waiting_for_review", nil
	case "IN_REVIEW":
		return "in_review", nil
	}
	return "", errReceipt
}
