package maint

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

func TestStatusInventory(t *testing.T) {
	r := setup(t)
	dir := filepath.Join(r.dir, "cache")
	s := &versionedTestStore{Store: r.s, gets: map[string]int{}}
	run := func() string {
		t.Helper()
		var out strings.Builder
		if err := Status(t.Context(), s, r.v, dir, &out, 4); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	reads := func() int {
		n := 0
		for key, count := range s.gets {
			if strings.HasPrefix(key, "commits/") || strings.HasPrefix(key, "snapshots/") {
				n += count
			}
		}
		clear(s.gets)
		return n
	}
	for age := 1; age <= 60; age++ {
		r.snapshot(t, "one", "files", age, nil)
	}
	id := r.snapshot(t, "two", "sql", 0, nil)
	cold := run()
	if n := reads(); n != 122 {
		t.Fatalf("cold GETs %d", n)
	}
	if run() != cold || reads() != 0 {
		t.Fatal("warm status reread headers")
	}
	newer := r.snapshot(t, "one", "files", 0, nil)
	if got := run(); !strings.Contains(got, newer) || !strings.Contains(got, id) || reads() != 2 {
		t.Fatal(got)
	}
	if err := s.Delete(t.Context(), "commits/"+newer); err != nil {
		t.Fatal(err)
	}
	if run() != cold || reads() != 0 {
		t.Fatal("deleted snapshot remained visible")
	}
	if err := os.WriteFile(verifyMetadataPath(filepath.Join(dir, "status"), r.v), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if run() != cold || reads() != 122 {
		t.Fatal("cache recovery")
	}
	s.omitETag = true
	if run() != cold || reads() != 122 {
		t.Fatal("missing ETag")
	}
	s.omitETag = false
	if run() != cold || reads() != 122 {
		t.Fatal("cache refill")
	}
	if err := s.PutNew(t.Context(), healthKey, []byte("failed")); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := Status(t.Context(), s, r.v, dir, &out); err == nil || !strings.Contains(out.String(), "integrity_failure=true") {
		t.Fatal(err, out.String())
	}
	if err := s.Delete(t.Context(), healthKey); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(t.Context(), "snapshots/"+id); err != nil {
		t.Fatal(err)
	}
	if err := Status(t.Context(), s, r.v, dir, &out); err == nil {
		t.Fatal("lost manifest masked by cache")
	}
}

type pruneOnList struct {
	store.Store
	id    string
	calls int
}

func (s *pruneOnList) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.Store.List(ctx, prefix)
	if prefix == "commits/" {
		s.calls++
		if s.calls == 1 && err == nil {
			err = s.Store.Delete(ctx, "commits/"+s.id)
		}
	}
	return keys, err
}

func TestStatusConcurrentPruneAndPagedManifest(t *testing.T) {
	r := setup(t)
	old := r.snapshot(t, "one", "old", 2, nil)
	id := r.commitSnapshot(t, model.Snapshot{Version: 2, Host: "one", Job: "new", Created: time.Now().UTC(), Pages: []string{strings.Repeat("a", 64)}})
	s := &pruneOnList{Store: r.s, id: old}
	var out strings.Builder
	if err := Status(t.Context(), s, r.v, r.dir, &out); err != nil || s.calls != 2 || strings.Contains(out.String(), old) || !strings.Contains(out.String(), id) {
		t.Fatal(err, s.calls, out.String())
	}
	if err := Verify(t.Context(), r.s, r.v, r.dir, 30, true); err == nil {
		t.Fatal("full verification must still detect a missing page")
	}
}

// Exercise the actual S3 client, including LIST/GET timestamp precision,
// without sending any request to a real bucket.
func TestStatusS3HTTP(t *testing.T) {
	r := setup(t)
	id := r.snapshot(t, "one", "files", 0, nil)
	objects := map[string][]byte{}
	for _, key := range []string{"commits/" + id, "snapshots/" + id} {
		data, e := r.s.Get(t.Context(), key)
		if e != nil {
			t.Fatal(e)
		}
		objects[key] = data
	}
	var headers, health atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method != "GET" {
			t.Errorf("unexpected write %s", q.Method)
			w.WriteHeader(403)
			return
		}
		if q.URL.Query().Get("list-type") == "2" {
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, "<ListBucketResult>")
			for key, b := range objects {
				if strings.HasPrefix(key, q.URL.Query().Get("prefix")) {
					fmt.Fprintf(w, `<Contents><Key>%s</Key><LastModified>2026-01-01T00:00:00.123Z</LastModified><ETag>"rev"</ETag><Size>%d</Size></Contents>`, key, len(b))
				}
			}
			fmt.Fprint(w, "</ListBucketResult>")
			return
		}
		key := strings.TrimPrefix(q.URL.Path, "/bucket/")
		if key == healthKey {
			health.Add(1)
			w.WriteHeader(404)
			fmt.Fprint(w, "<Error><Code>NoSuchKey</Code></Error>")
			return
		}
		b, ok := objects[key]
		if !ok {
			t.Errorf("unexpected GET %s", key)
			w.WriteHeader(403)
			return
		}
		headers.Add(1)
		w.Header().Set("Last-Modified", "Thu, 01 Jan 2026 00:00:00 GMT")
		w.Header().Set("ETag", `"rev"`)
		w.Write(b)
	}))
	defer server.Close()
	s, err := store.New(t.Context(), store.Config{Bucket: "bucket", Endpoint: server.URL, PathStyle: true, Region: "eu-central-1", AccessKeyID: "test", SecretAccessKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		var out strings.Builder
		if err := Status(t.Context(), s, r.v, r.dir, &out); err != nil || !strings.Contains(out.String(), id) {
			t.Fatal(err, out.String())
		}
		if headers.Load() != 2 || health.Load() != int32(i) {
			t.Fatalf("round %d: headers %d health %d", i, headers.Load(), health.Load())
		}
	}
}
