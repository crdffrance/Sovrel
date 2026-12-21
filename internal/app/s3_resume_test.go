package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"sovrel.local/sovrel/internal/store"
)

func TestTransferS3ResumeRequiresRevalidation(t *testing.T) {
	data := bytes.Repeat([]byte("test data."), 12000)
	const offset = 73019
	for _, stage := range []string{"resume", "owner changed", "no ranges"} {
		t.Run(stage, func(t *testing.T) {
			var requests, checks atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				issue := requests.Add(1)
				if r.Method != "GET" || r.URL.Path != "/bucket/packs/example" || r.Header.Get("Authorization") == "" || issue != checks.Load()+1 {
					t.Error("unsigned or unchecked request", issue, checks.Load())
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("ETag", `"etag"`)
				if issue == 2 {
					if stage == "owner changed" || r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", offset) || r.Header.Get("If-Match") != `"etag"` {
						t.Error("invalid resume request")
					}
					if stage == "no ranges" {
						w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
						return
					}
					w.Header().Set("Content-Length", fmt.Sprint(len(data)-offset))
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, len(data)-1, len(data)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(data[offset:])
					return
				}
				if issue > 3 || r.Header.Get("Range") != "" || r.Header.Get("If-Match") != "" {
					t.Error("unexpected request", issue)
				}
				w.Header().Set("Content-Length", fmt.Sprint(len(data)))
				if issue == 1 {
					// Deliberately close the stream before the declared byte count.
					_, _ = w.Write(data[:offset])
					return
				}
				_, _ = w.Write(data)
			}))
			defer server.Close()
			cfg := store.Config{Bucket: "bucket", Endpoint: server.URL, PathStyle: true, Region: "test-1", AccessKeyID: "fixture", SecretAccessKey: "fixture"}
			backend, err := store.OpenExisting(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			tr := &transferStore{current: backend, window: newS3FixedCeiling(2)}
			changed := errors.New("changed lock owner")
			tr.reconnect = func(ctx context.Context) (store.Store, func(), error) {
				checks.Add(1)
				if stage == "owner changed" {
					return nil, nil, changed
				}
				next, err := store.OpenExisting(ctx, cfg)
				return next, nil, err
			}
			got, err := tr.Get(t.Context(), "packs/example")
			if stage == "owner changed" {
				if !errors.Is(err, changed) || len(got) != 0 || requests.Load() != 1 || checks.Load() != 1 {
					t.Fatalf("continued after losing lock: %d requests %d checks err %v", requests.Load(), checks.Load(), err)
				}
				return
			}
			want := int32(2)
			if stage == "no ranges" {
				want++
			}
			if err != nil || !bytes.Equal(data, got) || requests.Load() != want || checks.Load() != want-1 {
				t.Fatalf("read %d bytes in %d requests after %d owner checks: %v", len(got), requests.Load(), checks.Load(), err)
			}
		})
	}
}
