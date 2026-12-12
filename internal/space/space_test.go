package space

import (
	"math"
	"path/filepath"
	"testing"
)

func TestPreflight(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "one", "two")
	if err := Check(dest, 1); err != nil {
		t.Fatal(err)
	}
	if Check(dest, math.MaxUint64) == nil || Require(dest, 22, 23) == nil || Require(dest, 22, 22) != nil {
		t.Fatal("invalid free space check")
	}
	if Bytes(math.MaxUint64, 512) != math.MaxUint64 {
		t.Fatal("overflow")
	}
}
