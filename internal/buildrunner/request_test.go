package buildrunner

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// roundTrip answers requests in memory, so that the time of a synctest bubble can pass.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(status int, body io.Reader) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(body), Header: http.Header{}}
}

func text(status int, body string) (*http.Response, error) {
	return answer(status, strings.NewReader(body)), nil
}

func TestRetryEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		err      error
		min, max time.Duration
		tries    int
	}{
		"network":   {errors.New("connection refused"), 9 * time.Minute, callTime, 24},
		"fault":     {&statusError{code: 503}, 9 * time.Minute, callTime, 24},
		"rate":      {&statusError{code: 429}, 9 * time.Minute, callTime, 24},
		"refused":   {&statusError{code: 401}, 0, 0, 1},
		"permanent": {permanentError{errors.New("read the file")}, 0, 0, 1},
		"success":   {nil, 0, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start, tries := time.Now(), 0
				err := retry(context.Background(), callTime, func() error { tries++; return tc.err })
				if took := time.Since(start); err != tc.err || took < tc.min || took > tc.max || tries < tc.tries || tries > 2*tc.tries {
					t.Fatalf("%d tries in %s: %v", tries, took, err)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		if err := retry(ctx, callTime, func() error { return errors.New("down") }); err == nil || time.Since(start) != 10*time.Second {
			t.Fatalf("after %s: %v", time.Since(start), err)
		}
	})
}

// A claim that never works ends before the control plane gives the build to another machine.
func TestClaimGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &Runner{URL: "http://control.test", LaunchToken: "launch", WorkDir: filepath.Join(t.TempDir(), "w"), HTTP: &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return text(http.StatusServiceUnavailable, `{"error": {"code": "internal", "message": "not yet"}}`)
		})}}
		start := time.Now()
		err := r.Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), "claim the build: NSGo Cloud answered") || !strings.HasSuffix(err.Error(), ": not yet") {
			t.Fatal(err)
		}
		if took := time.Since(start); took < 4*time.Minute || took > claimTime {
			t.Fatalf("gave up after %s", took)
		}
	})
}

func TestUnknownProtocolIsNamed(t *testing.T) {
	r := &Runner{URL: "http://control.test", LaunchToken: "launch", HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != ClaimPath {
			t.Errorf("the runner went on to %s", r.URL.Path)
		}
		return text(http.StatusOK, `{"build_id": 1, "session_token": "x"}`)
	})}}
	if err := r.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "speaks protocol 0") {
		t.Fatal(err)
	}
}

// stuckReader gives the first bytes and then nothing until its request ends.
type stuckReader struct {
	io.Reader
	ctx context.Context
}

func (s stuckReader) Read(p []byte) (int, error) {
	if n, err := s.Reader.Read(p); err == nil {
		return n, nil
	}
	<-s.ctx.Done()
	return 0, s.ctx.Err()
}

func TestSourceIsDownloadedAgain(t *testing.T) {
	archive := archiveOf(t, tar.Header{Name: "top/main.go", Typeflag: tar.TypeReg}).Bytes()
	old := archiveOf(t, tar.Header{Name: "top/old.go", Typeflag: tar.TypeReg}).Bytes()
	for name, tc := range map[string]struct {
		first func(*http.Request) (*http.Response, error)
		tries int
		fails string
	}{
		"no connection": {func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") }, 2, ""},
		"fault":         {func(*http.Request) (*http.Response, error) { return text(http.StatusBadGateway, "") }, 2, ""},
		"broken connection": {func(*http.Request) (*http.Response, error) {
			return answer(http.StatusOK, io.MultiReader(bytes.NewReader(old[:len(old)-20]), errReader{io.ErrUnexpectedEOF})), nil
		}, 2, ""},
		"stuck connection": {func(r *http.Request) (*http.Response, error) {
			return answer(http.StatusOK, stuckReader{bytes.NewReader(old[:len(old)-20]), r.Context()}), nil
		}, 2, ""},
		"not found":      {func(*http.Request) (*http.Response, error) { return text(http.StatusNotFound, "") }, 1, "GitHub answered"},
		"broken archive": {func(*http.Request) (*http.Response, error) { return text(http.StatusOK, "no archive") }, 1, "read the source archive"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				downloads, revokes := 0, 0
				client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodDelete {
						// The answer of the first try is lost.
						if revokes++; revokes == 1 {
							return nil, errors.New("connection reset")
						}
						return text(http.StatusUnauthorized, "")
					}
					if downloads++; downloads == 1 {
						return tc.first(r)
					}
					return answer(http.StatusOK, bytes.NewReader(archive)), nil
				})}
				dir := filepath.Join(t.TempDir(), "source")
				start := time.Now()
				err := fetchSource(context.Background(), client, Spec{GitHubAPI: "http://github.test", Repository: "acme/one", CommitSHA: "sha", SourceToken: "source-token"}, dir)
				if downloads != tc.tries || revokes != 2 || time.Since(start) > 2*time.Minute {
					t.Fatalf("%d downloads and %d revocations in %s: %v", downloads, revokes, time.Since(start), err)
				}
				if tc.fails != "" {
					if err == nil || !strings.Contains(err.Error(), tc.fails) {
						t.Fatal(err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "main.go" {
					t.Fatalf("source = %v, %v", entries, err)
				}
			})
		})
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestUploadsThatStop(t *testing.T) {
	const bucket = "http://secret-name.bucket.test/key"
	path := filepath.Join(t.TempDir(), "app.deb")
	if err := os.WriteFile(path, []byte("package"), 0o600); err != nil {
		t.Fatal(err)
	}
	upload := func(put func(*http.Request, int) (*http.Response, error), commit func(int) (*http.Response, error)) (puts, commits int, err error) {
		r := &Runner{URL: "http://control.test", HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == UploadPath:
				return text(http.StatusOK, `{"url": "`+bucket+`", "headers": {"Authorization": "signed"}}`)
			case r.URL.Path == CommitPath:
				commits++
				return commit(commits)
			case r.Header.Get("Authorization") != "signed" || r.ContentLength != 7:
				t.Errorf("put with %v and %d bytes", r.Header, r.ContentLength)
			}
			puts++
			return put(r, puts)
		})}}
		err = r.uploadFile(context.Background(), "session", path, "app.deb", nil)
		return puts, commits, err
	}
	ok := func(int) (*http.Response, error) { return text(http.StatusNoContent, "") }
	missing := func(int) (*http.Response, error) {
		return text(http.StatusNotFound, `{"error": {"code": "not_found", "message": "the package did not arrive"}}`)
	}
	received := func(r *http.Request, _ int) (*http.Response, error) {
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != "package" {
			t.Errorf("body = %q, %v", body, err)
		}
		return text(http.StatusOK, "")
	}

	t.Run("the first try stalls", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			puts, commits, err := upload(func(r *http.Request, try int) (*http.Response, error) {
				if try > 1 {
					return received(r, try)
				}
				r.Body.Read(make([]byte, 3))
				<-r.Context().Done()
				return nil, &url.Error{Op: "Put", URL: bucket, Err: r.Context().Err()}
			}, func(try int) (*http.Response, error) {
				if try == 1 {
					return missing(try)
				}
				return ok(try)
			})
			if err != nil || puts != 2 || commits != 2 || time.Since(start) > stallTime+5*time.Second {
				t.Fatalf("%d uploads, %d commits in %s: %v", puts, commits, time.Since(start), err)
			}
		})
	})
	t.Run("only the answer is lost", func(t *testing.T) {
		puts, commits, err := upload(func(r *http.Request, try int) (*http.Response, error) {
			received(r, try)
			return nil, errors.New("connection reset")
		}, ok)
		if err != nil || puts != 1 || commits != 1 {
			t.Fatalf("%d uploads, %d commits: %v", puts, commits, err)
		}
	})
	t.Run("the reason is the bucket's", func(t *testing.T) {
		puts, _, err := upload(func(*http.Request, int) (*http.Response, error) {
			return text(http.StatusForbidden, `<?xml version="1.0" encoding="UTF-8"?>
<Error><Code>SignatureDoesNotMatch</Code><Message>The signature does not match.</Message><AWSAccessKeyId>key-id</AWSAccessKeyId><CanonicalRequest>host:secret-name.bucket.test</CanonicalRequest></Error>`)
		}, missing)
		if err == nil || puts != 1 || !strings.HasPrefix(err.Error(), "the package storage answered") || !strings.HasSuffix(err.Error(), ": SignatureDoesNotMatch") {
			t.Fatalf("%d uploads: %v", puts, err)
		}
	})
	// S3 answers 400 when a connection was idle.
	t.Run("the bucket gives up waiting", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			puts, _, err := upload(func(r *http.Request, try int) (*http.Response, error) {
				if try > 1 {
					return received(r, try)
				}
				return text(http.StatusBadRequest, `<Error><Code>RequestTimeout</Code></Error>`)
			}, func(try int) (*http.Response, error) {
				if try == 1 {
					return missing(try)
				}
				return ok(try)
			})
			if err != nil || puts != 2 {
				t.Fatalf("%d uploads: %v", puts, err)
			}
		})
	})
	// Errors get into the log, and customers read it.
	t.Run("the address stays out of the error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			_, _, err := upload(func(*http.Request, int) (*http.Response, error) { return nil, errors.New("connection refused") }, missing)
			if err == nil || !strings.Contains(err.Error(), "connection refused") || strings.Contains(err.Error(), "secret-name") {
				t.Fatal(err)
			}
		})
	})
}
