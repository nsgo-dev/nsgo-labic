package server

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/blob"
)

func TestPackageLinkIsLimited(t *testing.T) {
	h := newAPIHarness(t, nil)
	h.app.cfg.BaseURL = h.server.URL
	client, build := h.client(t, h.alice, cloudapi.ScopeRead), h.newBuild(t)
	one, two := h.newPackage(t, build, "one.deb", "first package"), h.newPackage(t, build, "two.deb", "second")
	link, err := client.PackageLink(t.Context(), apiID(build.ID), apiID(one.ID), cloudapi.LinkInstall)
	h.must(t, err)
	if !link.ExpiresAt.Equal(h.clock.Add(blob.LinkLife)) || link.SHA256 != one.SHA256 || link.Size != one.Size {
		t.Fatalf("link = %+v", link)
	}
	get := func(address string) (int, http.Header, string) {
		t.Helper()
		resp, err := http.Get(address)
		h.must(t, err)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(body)
	}
	status, header, body := get(link.URL)
	if status != http.StatusOK || body != "first package" || !strings.Contains(header.Get("Content-Disposition"), "one.deb") || header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("download = %d %q %v", status, body, header)
	}

	if usage, err := h.store.PackageUsage(t.Context(), h.team.ID, buildPeriodStart(h.clock)); err != nil || usage.Served != int64(len("first package")) || usage.Linked != 0 {
		t.Fatalf("usage = %+v %v", usage, err)
	}

	address, err := url.Parse(link.URL)
	h.must(t, err)
	change := func(path string, query map[string]string) string {
		changed, values := *address, address.Query()
		changed.Path = path
		for key, value := range query {
			values.Set(key, value)
		}
		changed.RawQuery = values.Encode()
		return changed.String()
	}
	for what, changed := range map[string]string{
		"another package":  change("/package-links/"+apiID(build.ID)+"/"+apiID(two.ID), nil),
		"another build":    change("/package-links/9/"+apiID(one.ID), nil),
		"a later end":      change(address.Path, map[string]string{"expires": apiID(h.clock.Add(24 * time.Hour).Unix())}),
		"another account":  change(address.Path, map[string]string{"workspace": "9"}),
		"another mark":     change(address.Path, map[string]string{"signature": strings.Repeat("0", 64)}),
		"no mark":          change(address.Path, map[string]string{"signature": ""}),
		"a mark that isnt": change(address.Path, map[string]string{"signature": "xyz"}),
	} {
		if status, _, body := get(changed); status != http.StatusNotFound || strings.Contains(body, "package link") {
			t.Errorf("%s = %d %q", what, status, body)
		}
	}
	h.clock = h.clock.Add(blob.LinkLife)
	if status, _, _ := get(link.URL); status != http.StatusNotFound {
		t.Errorf("an old link = %d", status)
	}
	h.clock = h.clock.Add(-time.Minute)
	h.must(t, h.store.DeleteBuildArtifact(t.Context(), one.ID))
	if status, _, _ := get(link.URL); status != http.StatusNotFound {
		t.Errorf("a link to a deleted package = %d", status)
	}
	h.clock = h.clock.Add(25 * time.Hour)
	_, err = client.PackageLink(t.Context(), apiID(build.ID), apiID(two.ID), cloudapi.LinkInstall)
	wantCode(t, "an expired package", err, cloudapi.CodeNotFound)
}

func TestPackageLinkOfABucket(t *testing.T) {
	h := newAPIHarness(t, nil)
	h.app.UsePackageStore(&linkStore{files: map[string]string{}})
	build := h.newBuild(t)
	artifact := h.newPackage(t, build, "one.deb", "package")
	link, err := h.client(t, h.alice, cloudapi.ScopeRead).PackageLink(t.Context(), apiID(build.ID), apiID(artifact.ID), cloudapi.LinkDownload)
	if err != nil || !strings.HasPrefix(link.URL, "https://bucket.test/") {
		t.Fatalf("link = %+v, %v", link, err)
	}
	if usage, err := h.store.PackageUsage(t.Context(), h.team.ID, buildPeriodStart(h.clock)); err != nil || usage.Linked != artifact.Size || usage.Served != 0 {
		t.Fatalf("usage = %+v %v", usage, err)
	}
}
