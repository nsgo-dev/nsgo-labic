package main

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

var errVideo = errors.New("Apple has not confirmed the review video; the version was not resubmitted")

func validateParts(parts []cloudapi.VideoPart, size int64) error {
	var offset int64
	for _, part := range parts {
		u, err := url.Parse(part.URL)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" || !strings.HasSuffix(strings.ToLower(u.Hostname()), ".apple.com") || u.Fragment != "" || part.Method != http.MethodPut || part.Offset != offset || part.Length <= 0 || part.Length > size-offset {
			return errVideo
		}
		offset += part.Length
	}
	if offset != size || offset <= 0 {
		return errVideo
	}
	return nil
}

// Never send a Cloud token or follow redirects with the user's video. Signed transfer URLs must not appear in errors.
func putVideo(ctx context.Context, file *os.File, parts []cloudapi.VideoPart, size int64) error {
	if err := validateParts(parts, size); err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, part := range parts {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, part.URL, io.NewSectionReader(file, part.Offset, part.Length))
		if err != nil {
			return errVideo
		}
		req.ContentLength = part.Length
		for _, h := range part.RequestHeaders {
			req.Header.Set(h.Name, h.Value)
		}
		res, err := client.Do(req)
		if err != nil {
			return errVideo
		}
		res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return errVideo
		}
	}
	return nil
}

func attachVideo(ctx context.Context, c *cloudapi.Client, workspace string, in cloudapi.ProjectRequest, path string) error {
	ext := strings.ToLower(filepath.Ext(path))
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 1<<31-1 || ext != ".mov" && ext != ".mp4" {
		return errors.New("choose a local MP4 or MOV review video")
	}
	file, err := os.Open(path)
	if err != nil {
		return errVideo
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return errVideo
	}
	// App Store Connect requires the MD5 checksum for asset delivery.
	hash := md5.New()
	if n, err := io.Copy(hash, file); err != nil || n != info.Size() {
		return errVideo
	}
	video := &cloudapi.ReviewVideo{Size: info.Size(), Extension: ext, Checksum: fmt.Sprintf("%x", hash.Sum(nil)), Phase: "prepare"}
	in.Correction.Video = video
	work, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for {
		out, err := c.ConnectProject(work, workspace, in)
		if err != nil {
			return err
		}
		if out.Transfer == nil {
			return errVideo
		}
		switch out.Transfer.State {
		case "AWAITING_UPLOAD":
			if video.Phase != "prepare" || putVideo(work, file, out.Transfer.Operations, video.Size) != nil {
				return errVideo
			}
			video.Phase = "finish"
		case "UPLOAD_COMPLETE":
			video.Phase = "check"
			select {
			case <-work.Done():
				return errVideo
			case <-time.After(5 * time.Second):
			}
		case "COMPLETE":
			video.Phase = ""
			return nil
		default:
			return errVideo
		}
	}
}
