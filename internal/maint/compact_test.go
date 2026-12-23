package maint

import (
	"strings"
	"testing"
)

func TestCompactMembership(t *testing.T) {
	a, b, d := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	x := &compactIndex{slots: make(map[chunkID]packSlot), ordinals: make(map[string]uint32)}
	c := &catalog{compact: x}
	for i, index := range []map[string]int64{{a: 2, b: 3}, {a: 2, d: 3}, {a: 2}} {
		if err := x.add(string(rune('p'+i)), index); err != nil {
			t.Fatal(err)
		}
	}
	if c.at(a) != (location{"r", 2}) {
		t.Fatal(c.at(a))
	}
	for _, bad := range []string{"", strings.ToUpper(a), strings.Repeat("g", 64), a + "1"} {
		if _, ok := c.find(bad); ok {
			t.Fatal("invalid chunk accepted")
		}
	}
	if err := x.check("p", map[string][]byte{a: {1, 2}, b: {3, 4, 5}}); err != nil {
		t.Fatal(err)
	}
	if err := x.check("q", map[string][]byte{a: {1, 2}, d: {3, 4, 5}}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []map[string][]byte{{a: {1, 2}}, {a: {1, 2}, d: {3, 4, 5}}, {a: {1}, b: {3, 4, 5}}} {
		if x.check("p", bad) == nil {
			t.Fatal("corrupt pack accepted")
		}
	}
	if x.add("s", map[string]int64{a: 3}) == nil {
		t.Fatal("conflicting duplicate accepted")
	}
}

func TestDecodeChunkCanonicalBytes(t *testing.T) {
	const alphabet = "0123456789abcdef"
	id := []byte(strings.Repeat("0", 64))
	for i := range id {
		for b := range 256 {
			id[i] = byte(b)
			key, ok := decodeChunk(string(id))
			digit := strings.IndexByte(alphabet, byte(b))
			if ok != (digit >= 0) {
				t.Fatalf("offset %d byte %#x valid=%v", i, b, ok)
			}
			if ok {
				var want chunkID
				want[i/2] = byte(digit) << (4 * (1 - i%2))
				if key != want {
					t.Fatalf("offset %d byte %#x got %x", i, b, key)
				}
			}
		}
		id[i] = '0'
	}
}
