package store

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryObjectSizeLimits(t *testing.T) {
	s, err := New(t.Context(), Config{LocalPath: filepath.Join(t.TempDir(), "repository")})
	if err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte("x"), (3<<20)+1)
	if err := s.PutNew(t.Context(), "indexes/oversized", large); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), "indexes/oversized"); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("oversized unauthenticated index was accepted: %v", err)
	}
	// Version-one snapshot manifests can be much larger than indexes. Keep
	// their previous size allowance so existing restore points stay readable.
	if err := s.PutNew(t.Context(), "snapshots/legacy", large); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(t.Context(), "snapshots/legacy")
	if err != nil || !bytes.Equal(got, large) {
		t.Fatalf("large snapshot compatibility was lost: %v", err)
	}
	// S3 can omit Content-Length. The streaming limit must still reject data.
	if _, err := readObject(bytes.NewReader(large), -1, maxObjectSizeForKey("indexes/oversized")); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("oversized unknown-length index was accepted: %v", err)
	}
}
