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
