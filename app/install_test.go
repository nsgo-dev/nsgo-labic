package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func linkTo(url string, data []byte) cloudapi.PackageLink {
	sum := sha256.Sum256(data)
	return cloudapi.PackageLink{URL: url, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
}

func TestDownload(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 60_000)
	for name, test := range map[string]struct {
		// part is what an earlier attempt left.
		part []byte
		// serve is what the store has.
		serve    []byte
		ignore   bool
		requests string
		err      error
	}{
		"whole":                   {serve: data, requests: "all "},
		"continued":               {part: data[:100_000], serve: data, requests: "bytes=100000- "},
		"a store without ranges":  {part: data[:100_000], serve: data, ignore: true, requests: "bytes=100000- "},
		"already here":            {part: data, serve: data},
		"a longer part":           {part: append(bytes.Clone(data), 'x'), serve: data, requests: "all "},
		"other bytes":             {serve: bytes.Repeat([]byte("9876543210"), 60_000), requests: "all ", err: errChecksum},
		"more bytes":              {serve: append(bytes.Clone(data), 'x'), requests: "all ", err: errChecksum},
		"a part of other content": {part: bytes.Repeat([]byte("x"), 1000), serve: data, requests: "bytes=1000- ", err: errChecksum},
	} {
		t.Run(name, func(t *testing.T) {
			requests := ""
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if by := r.Header.Get("Range"); by != "" {
					requests += by + " "
				} else {
					requests += "all "
				}
				if test.ignore {
					r.Header.Del("Range")
				}
				http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(test.serve))
			}))
			defer server.Close()
			dir, link := t.TempDir(), linkTo(server.URL, data)
			part := filepath.Join(dir, link.SHA256+".apk.part")
			if test.part != nil {
				if err := os.WriteFile(part, test.part, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			path, err := download(t.Context(), server.Client(), link, dir, func(int64) {})
			if !errors.Is(err, test.err) {
				t.Fatalf("got error %v, want %v", err, test.err)
			}
			if requests != test.requests {
				t.Errorf("asked for %q, want %q", requests, test.requests)
			}
			if test.err != nil {
				// What is left must not spoil the next attempt.
				if info, err := os.Stat(part); err == nil && info.Size() > 0 {
					t.Error("the wrong bytes were kept")
				}
				return
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
				t.Errorf("stored %d other bytes: %v", len(got), err)
			}
			// The package is still there for the next press.
			requests = ""
			if again, err := download(t.Context(), server.Client(), link, dir, func(int64) {}); err != nil || again != path || requests != "" {
				t.Errorf("the second download asked for %q: %v", requests, err)
			}
		})
	}
}

func TestDownloadGoesOnAfterALoss(t *testing.T) {
	data, first := bytes.Repeat([]byte("0123456789"), 60_000), true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first {
			first = false
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			_, _ = w.Write(data[:200_000])
			return
		}
		if r.Header.Get("Range") != "bytes=200000-" {
			t.Errorf("asked for %q", r.Header.Get("Range"))
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer server.Close()
	dir, link := t.TempDir(), linkTo(server.URL, data)
	if _, err := download(t.Context(), server.Client(), link, dir, func(int64) {}); err == nil {
		t.Fatal("half a package passed")
	}
	if _, err := download(t.Context(), server.Client(), link, dir, func(int64) {}); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadNeedsAChecksum(t *testing.T) {
	for _, sum := range []string{"", "abc", "../../etc/passwd"} {
		link := cloudapi.PackageLink{URL: "https://packages.example/x", SHA256: sum, Size: 1}
		if _, err := download(context.Background(), http.DefaultClient, link, t.TempDir(), nil); !errors.Is(err, errChecksum) {
			t.Errorf("checksum %q: %v", sum, err)
		}
	}
}

func TestDownloadStaysOnHTTPS(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) }))
	defer plain.Close()
	secure := httptest.NewTLSServer(http.RedirectHandler(plain.URL, http.StatusFound))
	defer secure.Close()
	client := secure.Client()
	client.CheckRedirect = noDowngrade
	if _, err := download(t.Context(), client, linkTo(secure.URL, []byte("x")), t.TempDir(), func(int64) {}); !errors.Is(err, errLink) {
		t.Errorf("followed a redirect to plain http: %v", err)
	}
}

func TestCleanPackages(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	for name, age := range map[string]time.Duration{"old.apk": 48 * time.Hour, "old.apk.part": 25 * time.Hour, "new.apk": time.Minute} {
		path := filepath.Join(dir, name)
		if err := errors.Join(os.WriteFile(path, nil, 0o600), os.Chtimes(path, now, now.Add(-age))); err != nil {
			t.Fatal(err)
		}
	}
	cleanPackages(dir, now.Add(-24*time.Hour))
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "new") {
		t.Errorf("left %v: %v", entries, err)
	}
	cleanPackages(filepath.Join(dir, "missing"), now)
}
