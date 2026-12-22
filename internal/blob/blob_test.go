package blob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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

// bucket is a stand-in that checks digests and that every request is signed.
type bucket struct {
	mu    sync.Mutex
	files map[string]string
}

func (b *bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), algorithm+" Credential=id/") {
		http.Error(w, "unsigned", http.StatusForbidden)
		return
	}
	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		if digest := sha256.Sum256(body); hex.EncodeToString(digest[:]) != r.Header.Get("X-Amz-Content-Sha256") || r.ContentLength != int64(len(body)) {
			http.Error(w, "XAmzContentSHA256Mismatch", http.StatusBadRequest)
			return
		}
		b.files[r.URL.Path] = string(body)
	case http.MethodGet:
		body, ok := b.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	case http.MethodDelete:
		delete(b.files, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}
}

func TestStores(t *testing.T) {
	remote := &bucket{files: map[string]string{}}
	server := httptest.NewServer(remote)
	defer server.Close()
	s3, err := NewS3(server.URL+"/packages/", "auto", "id", "secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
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

func TestS3RefusesABadAddress(t *testing.T) {
	if _, err := NewS3("bucket", "auto", "id", "secret", nil); err == nil {
		t.Fatal("an address without a host was accepted")
	}
}
