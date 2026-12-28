package update

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func retryResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}
func retryTestClient(t *testing.T, step func(int) *http.Response) (*Client, *int) {
	t.Helper()
	n := new(int)
	return &Client{HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Scheme != "https" {
			t.Fatal("unexpected method or protocol")
		}
		*n++
		return step(*n), nil
	})}, wait: func(_ context.Context, d time.Duration) error {
		if d < time.Second || d > 31*time.Second {
			t.Fatal(d)
		}
		return nil
	}}, n
}

func TestUpdateRetryLimits(t *testing.T) {
	for _, test := range []struct {
		code, want int
		retry      string
	}{
		{401, 1, ""}, {403, 1, ""}, {404, 1, ""}, {408, 4, ""}, {429, 4, "1"}, {429, 1, "999999999999999999999999"},
		{403, 1, "90"}, {500, 4, ""}, {501, 1, ""}, {502, 4, ""}, {503, 4, ""}, {504, 4, ""},
	} {
		c, n := retryTestClient(t, func(_ int) *http.Response {
			r := retryResponse(test.code, "")
			r.Header.Set("Retry-After", test.retry)
			return r
		})
		_, err := c.fetch(t.Context(), "https://example.test/asset", 100)
		if err == nil || *n != test.want {
			t.Fatal(test, *n, err)
		}
	}
	for _, err := range []error{x509.UnknownAuthorityError{}, x509.HostnameError{}, context.Canceled, os.ErrPermission} {
		if transientRead(err) {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	h := http.Header{}
	h.Set("Retry-After", now.Add(8*time.Second).Format(http.TimeFormat))
	if serverDelay(h, now) != 8*time.Second {
		t.Fatal(h)
	}
	h.Del("Retry-After")
	h.Set("X-RateLimit-Remaining", "0")
	h.Set("X-RateLimit-Reset", fmt.Sprint(now.Unix()+40))
	if serverDelay(h, now) <= maxPause {
		t.Fatal(h)
	}
}

func TestUpdateRetriesRevalidateSignedRelease(t *testing.T) {
	get := func(name string) string {
		b, e := os.ReadFile(filepath.Join("testdata", name))
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	sums, sig := get("SHA256SUMS"), get("SHA256SUMS.sig")
	for _, tamper := range []bool{false, true} {
		c, n := retryTestClient(t, func(i int) *http.Response {
			switch i {
			case 1:
				return retryResponse(503, "")
			case 2:
				return retryResponse(200, `{"tag_name":"v0.1.2"}`)
			case 3:
				r := retryResponse(200, "short")
				r.ContentLength = 1000
				return r
			case 4:
				if tamper {
					return retryResponse(200, sums+"x")
				}
				return retryResponse(200, sums)
			case 5:
				return retryResponse(200, sig)
			}
			t.Fatal("retried after authentication failure")
			return nil
		})
		c.LatestURL = "https://example.test/latest"
		c.ReleaseURL = "https://example.test/releases"
		x, e := c.CheckForPlatformChannel(t.Context(), "v0.1.1", "linux", "arm64", "stable")
		if *n != 5 || tamper && (!errors.Is(e, ErrVerification) || x != nil) || !tamper && (e != nil || x.Tag != "v0.1.2") {
			t.Fatal(*n, e)
		}
	}
}
func TestUpdateRetryInterruptedArchive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive")
	const good = "all bytes"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(good)))
	c, n := retryTestClient(t, func(i int) *http.Response {
		if _, e := os.Lstat(path); !os.IsNotExist(e) {
			t.Fatal("partial archive not cleaned")
		}
		if i == 1 {
			r := retryResponse(200, "cut")
			r.ContentLength = int64(len(good))
			return r
		}
		return retryResponse(200, good)
	})
	if err := c.get(t.Context(), "https://example.test/a", "", maxArchive, func(r *http.Response) error { return storeArchive(r, path, digest) }); err != nil || *n != 2 {
		t.Fatal(err, *n)
	}
	b, e := os.ReadFile(path)
	if e != nil || string(b) != good {
		t.Fatal(e)
	}
	for _, test := range []struct {
		name, digest string
		want         error
	}{{path, digest, os.ErrExist}, {path + "bad", "bad", ErrVerification}} {
		bad, hits := retryTestClient(t, func(int) *http.Response { return retryResponse(200, good) })
		err := bad.get(t.Context(), "https://example.test/a", "", maxArchive, func(r *http.Response) error { return storeArchive(r, test.name, test.digest) })
		if !errors.Is(err, test.want) || *hits != 1 {
			t.Fatal(err, *hits)
		}
	}
}
func TestUpdateRetryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := 0
	c := NewClient()
	c.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) { n++; return nil, syscall.ECONNRESET })
	c.wait = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	if _, err := c.fetch(ctx, "https://example.test/a", 64); !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatal(err, n)
	}
}

func TestUpdateHTTPSRecovery(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch count.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.Header().Set("Content-Length", "15")
			_, _ = io.WriteString(w, "partial")
		default:
			_, _ = io.WriteString(w, "complete")
		}
	}))
	defer server.Close()
	c := NewClient()
	c.HTTP = server.Client()
	got, err := c.fetch(t.Context(), server.URL, 32)
	if err != nil || string(got) != "complete" || count.Load() != 3 {
		t.Fatal(err, count.Load())
	}
	if _, err = c.fetch(t.Context(), server.URL, 2); err == nil || count.Load() != 4 {
		t.Fatal("oversized response retried")
	}
}
