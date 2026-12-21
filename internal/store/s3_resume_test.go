package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func scriptedS3(rt transportFunc) *s3Store {
	cfg := staticS3Config("eu-west-1", "fixture", "fixture", "")
	cfg.HTTPClient = rt
	cfg.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	cfg.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = true
		o.BaseEndpoint = aws.String("https://s3.test")
		o.RetryMaxAttempts = 1
	})
	return &s3Store{bucket: "fixture", prefix: "test/", client: client}
}

type observedBody struct {
	io.Reader
	closed bool
}

func (b *observedBody) Close() error { b.closed = true; return nil }
func TestS3RangeResume(t *testing.T) {
	data := bytes.Repeat([]byte("immutable-data-"), 16384)
	const chunk = 18903
	for _, tc := range []struct {
		name  string
		calls int
		fail  bool
	}{
		{"resume twice", 3, false}, {"ignore range", 2, false}, {"always short", 3, true},
		{"response conflict", 2, true}, {"changed timestamp", 2, true}, {"encoded suffix", 2, true}, {"changed tag", 2, true}, {"changed version", 2, true}, {"wrong range", 2, true},
		{"wrong length", 2, true}, {"wrong status", 2, true}, {"weak tag", 1, true}, {"wildcard", 1, true},
		{"no ETag", 1, true}, {"lock", 1, true}, {"cancelled", 1, true}, {"no bytes", 1, true}, {"trailing", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			key := "packs/abc"
			if tc.name == "lock" {
				key = "control/lock-v1"
			}
			var calls int
			var last *observedBody
			s := scriptedS3(func(r *http.Request) (*http.Response, error) {
				if last != nil && !last.closed {
					t.Fatal("request body leaked")
				}
				if r.Method != "GET" || r.URL.Path != "/fixture/test/"+key || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
					t.Fatal("unexpected request")
				}
				start := calls * chunk
				calls++
				if calls > tc.calls {
					t.Fatal("too many attempts")
				}
				h := make(http.Header)
				h.Set("Etag", `"etag"`)
				h.Set("X-Amz-Version-Id", "v1")
				h.Set("Last-Modified", "Wed, 01 Jan 2025 00:00:00 GMT")
				res := &http.Response{Header: h, Request: r, StatusCode: 200, ContentLength: int64(len(data) - start)}
				end := len(data)
				if calls == 1 {
					if r.Header.Get("Range") != "" || r.Header.Get("If-Match") != "" {
						t.Fatal("unexpected range or pin")
					}
					end = chunk
					switch tc.name {
					case "weak tag":
						h.Set("Etag", `W/"weak"`)
					case "no ETag":
						h.Del("Etag")
					case "wildcard":
						h.Set("Etag", "*")
					case "cancelled":
						cancel()
					case "no bytes":
						end = 0
					case "trailing":
						res.ContentLength--
						end = len(data)
					}
				} else {
					if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", start) || r.Header.Get("If-Match") != `"etag"` {
						t.Fatal("unexpected range or revision")
					}
					res.StatusCode = 206
					h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
					switch tc.name {
					case "resume twice":
						if calls == 2 {
							end = 2 * chunk
						}
					case "always short":
						end = start + chunk
					case "ignore range":
						start = 0
						res.ContentLength = int64(len(data))
						h.Del("Content-Range")
						res.StatusCode = 200
					case "response conflict":
						res.StatusCode = 412
						h.Set("Content-Type", "application/xml")
						res.Body = io.NopCloser(strings.NewReader("<Error><Code>PreconditionFailed</Code></Error>"))
						return res, nil
					case "changed timestamp":
						h.Set("Last-Modified", "Thu, 02 Jan 2025 00:00:00 GMT")
					case "encoded suffix":
						h.Set("Content-Encoding", "gzip")
					case "changed tag":
						h.Set("Etag", `"changed"`)
					case "changed version":
						h.Set("X-Amz-Version-Id", "v2")
					case "wrong range":
						h.Set("Content-Range", "bytes 0-5/6")
					case "wrong status":
						res.StatusCode = 200
					case "wrong length":
						res.ContentLength--
					}
				}
				h.Set("Content-Length", fmt.Sprint(res.ContentLength))
				body := &observedBody{Reader: bytes.NewReader(data[start:end])}
				last = body
				res.Body = body
				return res, nil
			})
			var attempt ReadAttempt
			b, err := attempt.Get(ctx, s, key)
			for attempt.partial != nil {
				if !Transient(err) || len(b) > 0 {
					t.Fatal("returned partial data or attempted non-transient retry")
				}
				b, err = attempt.Get(ctx, s, key)
			}
			if calls != tc.calls || !last.closed || tc.fail != (err != nil) {
				t.Fatalf("calls=%d closed=%v err=%v", calls, last.closed, err)
			}
			if !tc.fail && !bytes.Equal(b, data) {
				t.Fatalf("bad content %d", len(b))
			}
			if tc.fail && len(b) > 0 {
				t.Fatal("returned partial body")
			}
			if strings.Contains(tc.name, "changed") || tc.name == "response conflict" {
				if !errors.Is(err, ErrConflict) {
					t.Fatalf("wrong conflict: %v", err)
				}
			}
			if tc.name == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func TestS3PageReadPrediction(t *testing.T) {
	var calls int
	s := scriptedS3(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "PUT" || r.Header.Get("If-None-Match") != "*" {
			t.Fatal("unconditional write")
		}
		response := &http.Response{Request: r, Header: make(http.Header), StatusCode: 200, Body: http.NoBody}
		if calls == 1 {
			response.Header.Set("Content-Type", "application/xml")
			response.Body = io.NopCloser(strings.NewReader("<Error><Code>PreconditionFailed</Code></Error>"))
			response.StatusCode = 412
		}
		return response, nil
	})
	if s.PreferPageRead() {
		t.Fatal("no prior duplicates")
	}
	if err := s.PutNew(t.Context(), "pages/one", []byte("existing")); !errors.Is(err, ErrExists) || !s.PreferPageRead() {
		t.Fatalf("duplicate not detected: %v", err)
	}
	if err := s.PutNew(t.Context(), "indexes/two", []byte("other")); err != nil || !s.PreferPageRead() {
		t.Fatalf("unrelated object changed hint: %v", err)
	}
	s.mode = "GOVERNANCE"
	if s.PreferPageRead() {
		t.Fatal("retention checks cannot be skipped")
	}
	s.mode = ""
	if err := s.PutNew(t.Context(), "pages/three", []byte("new")); err != nil || s.PreferPageRead() {
		t.Fatalf("stale hint after creation: %v", err)
	}
}
