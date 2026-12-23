package store

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestS3LatencyAndConditionalWrite(t *testing.T) {
	type request struct{ expect, signed, create string }
	observed := make(chan request, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" {
			http.Error(w, "error", 403)
			return
		}
		_, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Error(err)
		}
		observed <- request{r.Header.Get("Expect"), r.Header.Get("Authorization"), r.Header.Get("If-None-Match")}
	}))
	defer server.Close()
	raw, err := newS3WithPrivilege(t.Context(), Config{Endpoint: server.URL, Region: "us-east-1", Bucket: "sovreltest", PathStyle: true, AccessKeyID: "fixture", SecretAccessKey: "fixtureSecret"}, false)
	if err != nil {
		t.Fatal(err)
	}
	s := raw.(*s3Store)
	payload := bytes.Repeat([]byte{1}, 3<<20)
	put := func(key string, wantContinue bool) {
		t.Helper()
		if err := s.PutNew(t.Context(), key, payload); err != nil {
			t.Fatal(err)
		}
		got := <-observed
		if got.create != "*" || !strings.HasPrefix(got.signed, "AWS4-HMAC-SHA256 ") || (got.expect == "100-continue") != wantContinue {
			t.Fatalf("conditional signed upload %s, expect = %q", key, got.expect)
		}
	}
	s.observeRead(time.Second)
	put("packs/first", true)
	s.observeRead(time.Second)
	put("packs/second", false)
	put("pages/not-a-pack", true)
	s.observeRead(time.Millisecond)
	put("packs/fast", true)
	if _, err := s.Get(t.Context(), "packs/denied"); err == nil {
		t.Fatal("read error lost")
	}
}

// Long latency must not bypass either the retention headers or the
// confirmation of retention on a versioned object.
func TestS3DistantRetention(t *testing.T) {
	var put, head atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			if r.Header.Get("Expect") != "100-continue" || r.Header.Get("If-None-Match") != "*" || r.Header.Get("X-Amz-Object-Lock-Mode") != "GOVERNANCE" || r.Header.Get("X-Amz-Object-Lock-Retain-Until-Date") == "" || r.Header.Get("X-Amz-Checksum-Sha256") == "" {
				t.Error("missing lock, checksum or conditional write headers")
			}
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
			}
			put.Store(true)
		case http.MethodHead:
			head.Store(true)
			w.Header().Set("X-Amz-Version-Id", "fixture")
			// No retention date, simulating a store that ignored Object Lock.
		default:
			http.Error(w, "unexpected operation", 400)
		}
	}))
	defer server.Close()
	raw, err := newS3WithPrivilege(t.Context(), Config{Endpoint: server.URL, Region: "us-east-1", Bucket: "sovreltestlocked", PathStyle: true, AccessKeyID: "fixture", SecretAccessKey: "fixtureSecret", ObjectLockMode: "governance", ObjectLockDays: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	s := raw.(*s3Store)
	s.observeRead(time.Second)
	s.observeRead(time.Second)
	err = s.PutNew(t.Context(), "packs/locked", make([]byte, 3<<20))
	if !put.Load() || !head.Load() || err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatal("unconfirmed retention accepted or wrong error", err)
	}
}
