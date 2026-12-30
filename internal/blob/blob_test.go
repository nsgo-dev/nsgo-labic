package blob

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/blob/blobtest"
)

// TestPresignMatchesAWS uses the example of the S3 documentation, "Authenticating
// Requests: Using Query Parameters".
func TestPresignMatchesAWS(t *testing.T) {
	s, err := NewS3("https://examplebucket.s3.amazonaws.com", "us-east-1", "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := s.link("test.txt", nil, 24*time.Hour, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	const want = "https://examplebucket.s3.amazonaws.com/test.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if got != want {
		t.Fatalf("link = %s", got)
	}
}

func TestStores(t *testing.T) {
	_, s3 := newBucket(t)
	root := t.TempDir()
	for name, store := range map[string]Store{"dir": Dir(filepath.Join(root, "store")), "s3": s3} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(root, "upload-"+name)
			if err := os.WriteFile(path, []byte("package"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := store.Put(ctx, "1/2/abc", path, 7, sum("package")); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("the upload remains: %v", err)
			}
			file, err := store.Open(ctx, "1/2/abc")
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(file)
			file.Close()
			if string(body) != "package" {
				t.Fatalf("body = %q", body)
			}
			for range 2 {
				if err := store.Delete(ctx, "1/2/abc"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.Open(ctx, "1/2/abc"); err == nil {
				t.Fatal("the file remains")
			}
		})
	}
	if entries, err := os.ReadDir(filepath.Join(root, "store")); err != nil || len(entries) != 0 {
		t.Fatalf("folders remain: %v, %v", entries, err)
	}
	link, err := url.Parse(s3.Link("1/2/abc", "My App-1.0.dmg", time.Now()))
	if err != nil || link.Path != "/packages/1/2/abc" || link.Query().Get("response-content-disposition") != `attachment; filename="My App-1.0.dmg"` || strings.Contains(link.RawQuery, "+") {
		t.Fatalf("link = %v, %v", link, err)
	}
}

// newBucket returns a stand-in and the store that uses it.
func newBucket(t *testing.T) (*blobtest.Bucket, *S3) {
	t.Helper()
	remote := blobtest.New(t.TempDir())
	server := httptest.NewServer(remote)
	t.Cleanup(server.Close)
	s3, err := NewS3(server.URL+"/packages/", blobtest.Region, blobtest.KeyID, blobtest.SecretKey, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return remote, s3
}

// putGranted sends a body as a build machine does, with only what the grant holds.
func putGranted(t *testing.T, address string, header map[string]string, body string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, address, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range header {
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestGrantIsForOneFile(t *testing.T) {
	remote, s3 := newBucket(t)
	const key, content = "1/2/abc", "package"
	now := time.Now()
	address, header := s3.Grant(key, int64(len(content)), sum(content), now)
	if strings.Contains(address, blobtest.SecretKey) || strings.Contains(strings.Join(slices.Collect(maps.Values(header)), " "), blobtest.SecretKey) {
		t.Fatal("the grant holds the secret key")
	}
	with := func(name, value string) map[string]string {
		changed := maps.Clone(header)
		changed[name] = value
		return changed
	}
	old, oldHeader := s3.Grant(key, int64(len(content)), sum(content), now.Add(-16*time.Minute))
	for name, tc := range map[string]struct {
		address string
		header  map[string]string
		body    string
	}{
		"other bytes":             {address, header, "PACKAGE"},
		"other size":              {address, header, "package and more"},
		"other digest":            {address, with("X-Amz-Content-Sha256", sum("PACKAGE")), "PACKAGE"},
		"other key":               {strings.Replace(address, "abc", "abd", 1), header, content},
		"later time":              {address, with("X-Amz-Date", now.Add(time.Minute).UTC().Format(amzTime)), content},
		"after a quarter of hour": {old, oldHeader, content},
	} {
		if status := putGranted(t, tc.address, tc.header, tc.body); status/100 != 4 {
			t.Errorf("%s = %d", name, status)
		}
	}
	if paths := remote.Paths(); len(paths) != 0 {
		t.Fatalf("stored %v", paths)
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req, _ := http.NewRequest(method, address, nil)
		for name, value := range header {
			req.Header.Set(name, value)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s with the grant = %d", method, resp.StatusCode)
		}
	}
	if status := putGranted(t, address, header, content); status != http.StatusOK {
		t.Fatalf("put = %d", status)
	}
	if err := s3.Verify(context.Background(), key, int64(len(content)), sum(content)); err != nil {
		t.Fatal(err)
	}
}

func TestVerify(t *testing.T) {
	const key, content = "1/2/abc", "package"
	for name, tc := range map[string]struct {
		lax   bool
		body  string
		want  error
		reads int
	}{
		"nothing arrived":               {body: "", want: ErrMissing},
		"the bucket checks digests":     {body: content},
		"it does not, and all is well":  {lax: true, body: content, reads: 2},
		"it does not, and bytes differ": {lax: true, body: "PACKAGE", want: ErrDiffers, reads: 2},
	} {
		t.Run(name, func(t *testing.T) {
			remote, s3 := newBucket(t)
			if tc.lax {
				remote.IgnoreDigests()
			}
			address, header := s3.Grant(key, int64(len(content)), sum(content), time.Now())
			if tc.body != "" {
				if status := putGranted(t, address, header, tc.body); status != http.StatusOK {
					t.Fatalf("put = %d", status)
				}
			}
			for range 2 {
				if err := s3.Verify(context.Background(), key, int64(len(content)), sum(content)); !errors.Is(err, tc.want) {
					t.Fatalf("verify = %v", err)
				}
			}
			if reads := remote.Reads(); reads != tc.reads {
				t.Errorf("read %d files, want %d", reads, tc.reads)
			}
			if left := remote.Paths(); len(left) > 1 {
				t.Errorf("the check left %v", left)
			}
		})
	}

	remote, s3 := newBucket(t)
	address, header := s3.Grant(key, int64(len(content)), sum(content), time.Now())
	putGranted(t, address, header, content)
	if err := s3.Verify(context.Background(), key, 6, sum(content)); !errors.Is(err, ErrDiffers) {
		t.Fatalf("another size = %v", err)
	}
	// A bucket that is down says nothing about the file.
	remote.Answer(http.StatusServiceUnavailable)
	if err := s3.Verify(context.Background(), key, int64(len(content)), sum(content)); err == nil || errors.Is(err, ErrMissing) || errors.Is(err, ErrDiffers) {
		t.Fatalf("a bucket that is down = %v", err)
	}
	// The file of a bucket that takes none is not missing because of the machine.
	remote.Fill()
	if err := s3.Verify(context.Background(), "1/2/new", 7, sum(content)); err == nil || errors.Is(err, ErrMissing) {
		t.Fatalf("a bucket that takes no files = %v", err)
	}
}

func TestS3RefusesABadAddress(t *testing.T) {
	if _, err := NewS3("bucket", "auto", "id", "secret", nil); err == nil {
		t.Fatal("an address without a host was accepted")
	}
}
