package blob

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Direct is a Store that also takes files straight from build machines, which get no key of it.
type Direct interface {
	Store
	// Grant returns the address and the headers of a PUT request that stores exactly this file under this key. digest is its SHA-256 in hex. S3 takes the request for 15 minutes from now.
	Grant(key string, size int64, digest string, now time.Time) (address string, header map[string]string)
	// Verify looks at what a grant stored. It returns ErrMissing without a file, and ErrDiffers for a file with another size or digest.
	Verify(ctx context.Context, key string, size int64, digest string) error
}

// stallTime ends a check when the bucket sends nothing for so long. The runner still asks then, so the fault is known before it gives up.
const stallTime = time.Minute

var (
	ErrMissing = errors.New("blob: the file is not there")
	ErrDiffers = errors.New("blob: the file is not the one that was announced")
)

func (s *S3) Grant(key string, size int64, digest string, now time.Time) (string, map[string]string) {
	address := s.address(key)
	return address.String(), s.sign(http.MethodPut, address, size, digest, now)
}

// Verify asks the bucket for the size. It trusts the bucket with the digest only after the bucket has refused a file with a wrong one, and otherwise reads the file.
func (s *S3) Verify(ctx context.Context, key string, size int64, digest string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(stallTime, cancel)
	defer stall.Stop()
	resp, err := s.do(ctx, http.MethodHead, key, nil, 0, emptyDigest, http.StatusOK, http.StatusNotFound)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// A bucket that takes no files is why, unless the machine never sent its file.
		if err := s.tryWrite(ctx); err != nil {
			return fmt.Errorf("blob: the bucket takes no files: %w", err)
		}
		return ErrMissing
	}
	if resp.ContentLength != size {
		return ErrDiffers
	}
	checks, err := s.ChecksDigests(ctx)
	if checks || err != nil {
		return err
	}
	file, err := s.Open(ctx, key)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, moving{file, stall}); err != nil {
		return fmt.Errorf("blob: read: %w", err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return ErrDiffers
	}
	return nil
}

// moving puts off the end of a check while its file arrives.
type moving struct {
	io.Reader
	stall *time.Timer
}

func (m moving) Read(p []byte) (int, error) {
	n, err := m.Reader.Read(p)
	m.stall.Reset(stallTime)
	return n, err
}

func (s *S3) tryWrite(ctx context.Context) error {
	key := "check/" + rand.Text()
	resp, err := s.do(ctx, http.MethodPut, key, bytes.NewReader(nil), 0, emptyDigest, http.StatusOK)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return s.Delete(ctx, key)
}

// digestCheck is what a bucket did with a file that does not have the signed digest.
type digestCheck struct {
	mu     sync.Mutex
	known  bool
	checks bool
}

// ChecksDigests reports whether the bucket refuses a file that does not have the signed digest. It tries that once.
func (s *S3) ChecksDigests(ctx context.Context) (bool, error) {
	s.digests.mu.Lock()
	defer s.digests.mu.Unlock()
	if s.digests.known {
		return s.digests.checks, nil
	}
	const content = "x"
	key := "check/" + rand.Text()
	resp, err := s.do(ctx, http.MethodPut, key, bytes.NewReader([]byte(content)), int64(len(content)), sum("not "+content), http.StatusOK, http.StatusBadRequest)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	s.digests.known, s.digests.checks = true, resp.StatusCode == http.StatusBadRequest
	if !s.digests.checks {
		slog.Warn("the bucket accepts files that do not have the signed SHA-256, so the control plane reads every package after its upload")
		if err := s.Delete(ctx, key); err != nil {
			slog.Error("delete the file of a bucket check failed", "key", key, "error", err)
		}
	}
	return s.digests.checks, nil
}
