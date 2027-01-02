package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func receivePackage(ctx context.Context, c *cloudapi.Client, b cloudapi.BuildDetail, commit string) error {
	ready, err := waitForPackage(ctx, c, b, commit)
	if err != nil {
		return err
	}
	_, err = downloadPackage(ctx, c, ready, ".")
	return err
}

func waitForPackage(ctx context.Context, c *cloudapi.Client, b cloudapi.BuildDetail, commit string) (cloudapi.BuildDetail, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	id, asked := b.ID, false
	for !b.Status.Ended() {
		if said := approvalNeeded(b); said != "" && !asked {
			asked = true
			fmt.Println(said)
		}
		select {
		case <-ctx.Done():
			if b.Status == cloudapi.BuildAwaitingApproval {
				return b, fmt.Errorf("nobody has approved the build yet; once it is approved, its package is at %s/builds/%s", server, b.ID)
			}
			return b, ctx.Err()
		case <-time.After(5 * time.Second):
		}
		next, err := c.Build(ctx, id)
		if err != nil {
			return b, err
		}
		if next.Status != b.Status {
			fmt.Printf("Build %s  %s\n", id, next.Status)
		}
		b = next
	}
	if b.Status != cloudapi.BuildSucceeded {
		return b, fmt.Errorf("build %s %s: %s", id, b.Status, b.Reason)
	}
	if b.ID != id || b.CommitSHA != commit || b.Signing != cloudapi.SigningSigned || b.Channel != cloudapi.ChannelStore {
		return b, errors.New("signed store build could not be verified")
	}
	return b, nil
}

func downloadPackage(ctx context.Context, c *cloudapi.Client, b cloudapi.BuildDetail, dir string) (string, error) {
	ext := ".ipa"
	if b.Target == "android_arm64" {
		ext = ".aab"
	}
	var pkg cloudapi.Package
	for _, p := range b.Packages {
		if filepath.Ext(p.Name) == ext {
			if pkg.ID != "" {
				return "", errors.New("ambiguous store packages")
			}
			pkg = p
		}
	}
	if pkg.ID == "" || pkg.Size <= 0 || pkg.Size > 16<<30 {
		return "", errors.New("missing or invalid store package")
	}
	link, err := c.PackageLink(ctx, b.ID, pkg.ID, cloudapi.LinkDownload)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(link.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || link.Size != pkg.Size || link.SHA256 != pkg.SHA256 {
		return "", errors.New("invalid package link")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.URL, nil)
	if err != nil {
		return "", errors.New("invalid download request")
	}
	// The URL is a short-lived capability. Never send the CLI token or include the URL in diagnostics.
	downloader := http.Client{Timeout: 20 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := downloader.Do(req)
	if err != nil {
		return "", errors.New("package download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("package download failed (HTTP %d)", resp.StatusCode)
	}
	file, err := storeVerified(dir, ext, resp.Body, pkg)
	if err != nil {
		return "", err
	}
	fmt.Printf("Verified %s  SHA-256 %s\n", file, pkg.SHA256)
	return file, nil
}

// approvalNeeded says where to approve a build that waits for it.
func approvalNeeded(b cloudapi.BuildDetail) string {
	if b.Status != cloudapi.BuildAwaitingApproval {
		return ""
	}
	return fmt.Sprintf("Build %s waits until an owner or admin approves it: %s/builds/%s", b.ID, server, b.ID)
}

func storeVerified(dir, ext string, src io.Reader, pkg cloudapi.Package) (string, error) {
	f, err := os.CreateTemp(dir, "nsgo-*"+ext)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, digest), io.LimitReader(src, pkg.Size+1))
	closed := f.Close()
	if err != nil || closed != nil || n != pkg.Size || fmt.Sprintf("%x", digest.Sum(nil)) != pkg.SHA256 {
		os.Remove(f.Name())
		return "", errors.New("incomplete package or SHA-256 mismatch")
	}
	return f.Name(), nil
}
