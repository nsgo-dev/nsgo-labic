// Package blobtest is a stand-in for a bucket with the S3 API. It checks signatures as the documentation of Signature Version 4 describes, without the code under test.
package blobtest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	KeyID     = "id"
	SecretKey = "secret"
	Region    = "auto"
	// signatureLife is how far the time of a signed request may be from now.
	signatureLife = 15 * time.Minute
	timeFormat    = "20060102T150405Z"
)

// Bucket serves one bucket for the key KeyID.
type Bucket struct {
	dir string
	mu  sync.Mutex
	// files maps the paths of requests to files in dir.
	files map[string]string
	// lax buckets take files that do not have the signed digest.
	lax bool
	// status answers every request instead, or only uploads when full is set, unless it is 0.
	status int
	full   bool
	reads  int
}

// New returns an empty bucket that keeps its files in dir.
func New(dir string) *Bucket { return &Bucket{dir: dir, files: map[string]string{}} }

// IgnoreDigests makes the bucket take files that do not have the signed digest.
func (b *Bucket) IgnoreDigests() { b.mu.Lock(); defer b.mu.Unlock(); b.lax = true }

// Answer makes every request end with the status, until it is 0 again.
func (b *Bucket) Answer(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status, b.full = status, false
}

// Fill makes the bucket refuse every upload.
func (b *Bucket) Fill() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.status, b.full = http.StatusForbidden, true
}

// Paths returns the paths of all files, sorted.
func (b *Bucket) Paths() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.files))
}

// Reads returns how many files were downloaded.
func (b *Bucket) Reads() int { b.mu.Lock(); defer b.mu.Unlock(); return b.reads }

func digest(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

func sum(text string) string {
	h := sha256.New()
	io.WriteString(h, text)
	return digest(h)
}

// signature repeats the calculation of the caller. The credential is keyID/day/region/s3/aws4_request.
func signature(r *http.Request, query, names, payload, at, credential string) string {
	canonical := ""
	for name := range strings.SplitSeq(names, ";") {
		value := r.Header.Get(name)
		switch name {
		case "host":
			value = r.Host
		case "content-length":
			value = strconv.FormatInt(r.ContentLength, 10)
		}
		canonical += name + ":" + strings.TrimSpace(value) + "\n"
	}
	_, scope, _ := strings.Cut(credential, "/")
	request := strings.Join([]string{r.Method, r.URL.EscapedPath(), query, canonical, names, payload}, "\n")
	key := []byte("AWS4" + SecretKey)
	for _, part := range append(strings.Split(scope, "/"), strings.Join([]string{"AWS4-HMAC-SHA256", at, scope, sum(request)}, "\n")) {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(part))
		key = mac.Sum(nil)
	}
	return hex.EncodeToString(key)
}

// refusal returns why the bucket does not take the request, or an empty string.
func refusal(r *http.Request) string {
	var query, names, payload, at, credential, given string
	life := signatureLife
	if link := r.URL.Query(); link.Get("X-Amz-Signature") != "" {
		names, at, credential, given, payload = link.Get("X-Amz-SignedHeaders"), link.Get("X-Amz-Date"), link.Get("X-Amz-Credential"), link.Get("X-Amz-Signature"), "UNSIGNED-PAYLOAD"
		seconds, _ := strconv.Atoi(link.Get("X-Amz-Expires"))
		life = time.Duration(seconds) * time.Second
		link.Del("X-Amz-Signature")
		query = strings.ReplaceAll(link.Encode(), "+", "%20")
	} else {
		fields, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
		if !ok {
			return "AccessDenied"
		}
		parts, _ := url.ParseQuery(strings.ReplaceAll(strings.ReplaceAll(fields, ";", "%3B"), ", ", "&"))
		names, credential, given = parts.Get("SignedHeaders"), parts.Get("Credential"), parts.Get("Signature")
		at, payload, query = r.Header.Get("X-Amz-Date"), r.Header.Get("X-Amz-Content-Sha256"), r.URL.RawQuery
	}
	signed, err := time.Parse(timeFormat, at)
	if err != nil {
		return "AccessDenied"
	}
	if age := time.Since(signed); age > life || age < -signatureLife {
		return "RequestTimeTooSkewed"
	}
	if credential != KeyID+"/"+signed.Format("20060102")+"/"+Region+"/s3/aws4_request" || given != signature(r, query, names, payload, at, credential) {
		return "SignatureDoesNotMatch"
	}
	return ""
}

func (b *Bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	status, lax := b.status, b.lax
	if b.full && r.Method != http.MethodPut {
		status = 0
	}
	b.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if reason := refusal(r); reason != "" {
		http.Error(w, reason, http.StatusForbidden)
		return
	}
	switch r.Method {
	case http.MethodPut:
		file, err := os.CreateTemp(b.dir, "file-*")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		h := sha256.New()
		size, err := io.Copy(io.MultiWriter(h, file), r.Body)
		file.Close()
		reason := ""
		switch {
		case err != nil || size != r.ContentLength:
			reason = "IncompleteBody"
		case !lax && digest(h) != r.Header.Get("X-Amz-Content-Sha256"):
			reason = "XAmzContentSHA256Mismatch"
		}
		if reason != "" {
			os.Remove(file.Name())
			http.Error(w, reason, http.StatusBadRequest)
			return
		}
		b.mu.Lock()
		b.files[r.URL.Path] = file.Name()
		b.mu.Unlock()
	case http.MethodGet, http.MethodHead:
		b.mu.Lock()
		path, ok := b.files[r.URL.Path]
		if r.Method == http.MethodGet {
			b.reads++
		}
		b.mu.Unlock()
		file, err := os.Open(path)
		if !ok || err != nil {
			http.Error(w, "NoSuchKey", http.StatusNotFound)
			return
		}
		defer file.Close()
		http.ServeContent(w, r, "", time.Time{}, file)
	case http.MethodDelete:
		b.mu.Lock()
		delete(b.files, r.URL.Path)
		b.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}
