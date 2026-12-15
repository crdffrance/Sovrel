package engine

import (
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"slices"
	"sovrel.local/sovrel/internal/model"
	"testing"
)

func TestPreparedSQLBoundaries(t *testing.T) {
	b := make([]byte, 16<<20)
	rand.New(rand.NewSource(42)).Read(b)
	cuts := PrepareSQL(bytes.NewReader(b))
	splitter := newSplitter(bytes.NewReader(b))
	var expected []int
	for {
		part, e := splitter.Next(nil)
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		expected = append(expected, len(part.Data))
	}
	if len(cuts) < 2 || !slices.Equal(cuts, expected) {
		t.Fatal(cuts, expected)
	}
	if !highEntropy(b) || highEntropy(bytes.Repeat([]byte("abcd"), 65536)) {
		t.Fatal("compression selection")
	}
}
func TestMassChanges(t *testing.T) {
	var baseline changeIndex
	baseline.load(nil)
	add := func(x *changeIndex, i int, ext, chunk string) {
		x.add(model.Entry{Path: fmt.Sprint(i) + ext, Kind: "file", Chunks: []string{chunk}})
	}
	for i := range 100 {
		add(&baseline, i, ".txt", "a")
	}
	for _, n := range []int{9, 10, 60} {
		var x, y changeIndex
		x.load(baseline.rows)
		y.load(baseline.rows)
		for i := range 100 {
			if i < n {
				add(&x, i, ".locked", "b")
				add(&y, i, ".txt", "b")
			} else {
				add(&x, i, ".txt", "a")
				add(&y, i, ".txt", "a")
			}
		}
		if (x.warning() != "") != (n >= 10) || (y.warning() != "") != (n >= 60) {
			t.Fatal(n, x.warning(), y.warning())
		}
	}
}
