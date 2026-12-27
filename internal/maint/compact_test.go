package maint

import (
	"fmt"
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

func TestCatalogThresholds(t *testing.T) {
	repo := setup(t)
	for i := 1; i <= 32; i++ {
		repo.chunks(t, fmt.Sprintf("payload-%d", i))
		if i != 8 && i != 31 && i != 32 {
			continue
		}
		c, err := loadCatalog(t.Context(), repo.s, repo.v, 2, true)
		if err != nil {
			t.Fatal(err)
		}
		if (c.compact != nil) != (i >= 32) {
			t.Fatalf("unexpected verification layout with %d packs", i)
		}
		dense, err := loadCatalogIDs(t.Context(), repo.s, repo.v, 2, c.packs, c.packs, true)
		if err != nil {
			t.Fatal(err)
		}
		if dense.compact == nil {
			t.Fatal("expected compact index for dense restore")
		}
		for j := 1; j <= i; j++ {
			id := repo.v.ID("chunk", []byte(fmt.Sprintf("payload-%d", j)))
			loc, ok := c.find(id)
			if actual, present := dense.find(id); !present || !ok || actual != loc {
				t.Fatalf("incorrect location %d at %d", j, i)
			}
		}
	}
}

func TestDenseMembershipRequiresAuthenticatedIndex(t *testing.T) {
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	key, _ := decodeChunk(a)
	other, _ := decodeChunk(b)
	rows := []denseFile{{id: key, size: 2}, {id: other, size: 3}, {id: key, size: 2}}
	d := &denseTree{count: 3, order: []string{"d"}, folders: map[string]*denseFolder{"d": {files: rows}}}
	x := &compactIndex{ordinals: make(map[string]uint32)}
	if err := x.bindDense(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if _, ok := x.lookup(key); ok {
		t.Fatal("unverified hint")
	}
	if err := x.add("p", map[string]int64{a: 2, c: 3}); err != nil {
		t.Fatal(err)
	}
	cat := &catalog{compact: x}
	if d.matches(t.Context(), cat) {
		t.Fatal("accepted missing index member")
	}
	if err := x.add("q", map[string]int64{a: 2, b: 3}); err != nil {
		t.Fatal(err)
	}
	if !d.matches(t.Context(), cat) || cat.at(c) != (location{"p", 3}) || cat.at(a) != (location{"q", 2}) {
		t.Fatal("wrong resolved pack")
	}
	if err := x.check("p", map[string][]byte{a: {1, 2}, c: {1, 2, 3}}); err != nil {
		t.Fatal(err)
	}
	if x.check("p", map[string][]byte{a: {1, 2}, b: {1, 2, 3}}) == nil {
		t.Fatal("accepted substitution from another pack")
	}
	if x.add("r", map[string]int64{a: 3}) == nil {
		t.Fatal("conflicting sizes")
	}
}

func TestDenseTableSpill(t *testing.T) {
	x := &compactIndex{ordinals: make(map[string]uint32)}
	d := &denseTree{count: 1, order: []string{"a"}, folders: map[string]*denseFolder{"a": {files: []denseFile{{id: chunkID{}, size: 4}}}}}
	if err := x.bindDense(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{strings.Repeat("0", 64): 4, strings.Repeat("1", 64): 5}
	if err := x.add("p", ids); err != nil {
		t.Fatal(err)
	}
	if len(x.slots) != 1 {
		t.Fatal("expected collision fallback")
	}
	for id, size := range ids {
		key, _ := decodeChunk(id)
		if v, ok := x.lookup(key); !ok || v.size != uint32(size) {
			t.Fatal(id, v, ok)
		}
	}
}

func TestDenseMembershipRepeatedTags(t *testing.T) {
	tree := &denseTree{folders: map[string]*denseFolder{}}
	x := &compactIndex{ordinals: make(map[string]uint32)}
	m := map[string]int64{}
	for i := range 5 {
		name := fmt.Sprint(i)
		dir := &denseFolder{}
		for j := range 1000 {
			id := fmt.Sprintf("%064x", i*1000+j)
			key, _ := decodeChunk(id)
			dir.files = append(dir.files, denseFile{id: key, size: uint32(j + 1)})
			m[id] = int64(j + 1)
			tree.count++
		}
		tree.order = append(tree.order, name)
		tree.folders[name] = dir
	}
	if err := x.bindDense(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	if err := x.add("p", m); err != nil {
		t.Fatal(err)
	}
	for id, n := range m {
		key, _ := decodeChunk(id)
		slot, ok := x.lookup(key)
		if !ok || slot.ordinal != 0 || int64(slot.size) != n {
			t.Fatal(id)
		}
	}
	key, _ := decodeChunk(fmt.Sprintf("%064x", 6001))
	if _, ok := x.lookup(key); ok {
		t.Fatal("tag collision accepted")
	}
}
