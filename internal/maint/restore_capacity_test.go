package maint

import "testing"

func TestRestorePackCapacity(t *testing.T) {
	for _, c := range []struct {
		m    uint64
		w, n int
	}{{0, 8, 4}, {255 << 20, 3, 4}, {1 << 30, 1, 4}, {512 << 20, 4, 6}, {8 << 30, 16, 8}} {
		if got := packCapacity(c.m, c.w); got != c.n {
			t.Fatal(c, got)
		}
	}
}
