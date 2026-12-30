package blob

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// LinkLife is how long a download may take to start.
const LinkLife = 5 * time.Minute

const (
	algorithm       = "AWS4-HMAC-SHA256"
	emptyDigest     = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	unsignedPayload = "UNSIGNED-PAYLOAD"
	amzTime         = "20060102T150405Z"
)

// S3 keeps files in a bucket of any service with the S3 API. Requests use
// Signature Version 4.
type S3 struct {
	bucket    *url.URL
	region    string
	keyID     string
	secretKey string
	http      *http.Client
	now       func() time.Time

	digests digestCheck
}

// NewS3 returns a store for the bucket at an address such as
// https://bucket.s3.eu-central-1.amazonaws.com or https://s3.example.com/bucket.
func NewS3(bucketURL, region, keyID, secretKey string, hc *http.Client) (*S3, error) {
	bucket, err := url.Parse(strings.TrimRight(bucketURL, "/"))
	if err != nil || bucket.Host == "" || bucket.RawQuery != "" {
		return nil, errors.New("blob: the bucket address is not valid")
	}
	return &S3{bucket: bucket, region: region, keyID: keyID, secretKey: secretKey, http: hc, now: time.Now}, nil
}

func (s *S3) address(key string) *url.URL {
	address := *s.bucket
	address.Path += "/" + key
	return &address
}

func sum(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

// signature signs a canonical request made of its parts.
func (s *S3) signature(method string, address *url.URL, headers [][2]string, payload string, at time.Time) (signed, signature string) {
	canonical, names := "", []string{}
	for _, header := range headers {
		canonical += header[0] + ":" + header[1] + "\n"
		names = append(names, header[0])
	}
	signed = strings.Join(names, ";")
	request := strings.Join([]string{method, address.EscapedPath(), address.RawQuery, canonical, signed, payload}, "\n")
	day := at.Format("20060102")
	text := strings.Join([]string{algorithm, at.Format(amzTime), s.scope(at), sum(request)}, "\n")
	key := []byte("AWS4" + s.secretKey)
	for _, part := range []string{day, s.region, "s3", "aws4_request", text} {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(part))
		key = mac.Sum(nil)
	}
	return signed, hex.EncodeToString(key)
}

func (s *S3) scope(at time.Time) string {
	return at.Format("20060102") + "/" + s.region + "/s3/aws4_request"
}

// link presigns a GET request.
func (s *S3) link(key string, extra url.Values, life time.Duration, at time.Time) string {
	at = at.UTC()
	query := url.Values{
		"X-Amz-Algorithm": {algorithm}, "X-Amz-Credential": {s.keyID + "/" + s.scope(at)},
		"X-Amz-Date": {at.Format(amzTime)}, "X-Amz-Expires": {strconv.Itoa(int(life.Seconds()))}, "X-Amz-SignedHeaders": {"host"},
	}
	for name, values := range extra {
		query[name] = values
	}
	address := s.address(key)
	// Signature Version 4 wants %20 for a space. Encode writes a plus sign as
	// %2B, so every remaining plus is a space.
	address.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	_, signature := s.signature(http.MethodGet, address, [][2]string{{"host", address.Host}}, unsignedPayload, at)
	address.RawQuery += "&X-Amz-Signature=" + signature
	return address.String()
}

func (s *S3) Link(key, name string, now time.Time) string {
	return s.link(key, url.Values{
		"response-content-disposition": {mime.FormatMediaType("attachment", map[string]string{"filename": name})},
		"response-content-type":        {"application/octet-stream"},
	}, LinkLife, now)
}

// sign returns the headers that authorize one request with exactly this body.
func (s *S3) sign(method string, address *url.URL, size int64, digest string, at time.Time) map[string]string {
	at = at.UTC()
	headers := [][2]string{{"host", address.Host}, {"x-amz-content-sha256", digest}, {"x-amz-date", at.Format(amzTime)}}
	if method == http.MethodPut {
		headers = append([][2]string{{"content-length", strconv.FormatInt(size, 10)}}, headers...)
	}
	// The store checks the body against the signed digest.
	signed, signature := s.signature(method, address, headers, digest, at)
	return map[string]string{
		"X-Amz-Content-Sha256": digest,
		"X-Amz-Date":           at.Format(amzTime),
		"Authorization":        fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s", algorithm, s.keyID, s.scope(at), signed, signature),
	}
}

func (s *S3) do(ctx context.Context, method, key string, body io.Reader, size int64, digest string, accept ...int) (*http.Response, error) {
	address := s.address(key)
	req, err := http.NewRequestWithContext(ctx, method, address.String(), body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	for name, value := range s.sign(method, address, size, digest, s.now()) {
		req.Header.Set(name, value)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	for _, status := range accept {
		if resp.StatusCode == status {
			return resp, nil
		}
	}
	defer resp.Body.Close()
	message, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
	return nil, fmt.Errorf("blob: %s: %s: %s", method, resp.Status, message)
}

func (s *S3) Put(ctx context.Context, key, path string, size int64, digest string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	// NopCloser keeps the transport from closing the file twice.
	resp, err := s.do(ctx, http.MethodPut, key, io.NopCloser(file), size, digest, http.StatusOK)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return os.Remove(path)
}

func (s *S3) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := s.do(ctx, http.MethodGet, key, nil, 0, emptyDigest, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	resp, err := s.do(ctx, http.MethodDelete, key, nil, 0, emptyDigest, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
