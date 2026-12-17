package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"slices"
	"sovrel.local/sovrel/internal/model"
	"testing"
	"testing/iotest"
	"time"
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

func TestStagedSQLMatchesSerialChunks(t *testing.T) {
	f := setup(t)
	f.job.Roots = nil
	f.job.Database = &model.Database{Name: "db", Consistency: model.SQLBestEffort}
	data := make([]byte, 16<<20)
	rand.New(rand.NewSource(42)).Read(data)
	f.opt.Dump = func(_ context.Context, _ model.Job, consume func(io.Reader, time.Time) error) error {
		return consume(bytes.NewReader(data), time.Time{})
	}
	first, _ := f.backup(t)
	f.opt.SQLChunks = new([]int)
	second, st := f.backup(t)
	if !slices.Equal(first.Entries[0].Chunks, second.Entries[0].Chunks) || st.UploadedBytes != 0 || st.ReusedBytes != int64(len(data)) {
		t.Fatal("stream changed", st)
	}
	fail := errors.New("source interrupted")
	f.opt.Dump = func(_ context.Context, _ model.Job, consume func(io.Reader, time.Time) error) error {
		return consume(io.MultiReader(bytes.NewReader(data), iotest.ErrReader(fail)), time.Time{})
	}
	if _, _, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	f.opt.PaceSource = func(context.Context, int) error { return fail }
	if _, _, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job); !errors.Is(err, fail) {
		t.Fatal(err)
	}
}

func BenchmarkSQLStream(b *testing.B) {
	data := make([]byte, 32<<20)
	rand.New(rand.NewSource(42)).Read(data)
	for _, overlap := range []bool{false, true} {
		b.Run(fmt.Sprintf("overlap=%v", overlap), func(b *testing.B) {
			f := setup(b)
			f.job.Roots = nil
			f.job.Database = &model.Database{Name: "db", Consistency: model.SQLBestEffort}
			f.opt.Dump = func(_ context.Context, _ model.Job, consume func(io.Reader, time.Time) error) error {
				return consume(bytes.NewReader(data), time.Time{})
			}
			if overlap {
				f.opt.SQLChunks = new([]int)
			}
			run := func() {
				if _, _, err := Backup(b.Context(), f.store, f.vault, f.opt, f.job); err != nil {
					b.Fatal(err)
				}
			}
			run()
			b.SetBytes(int64(len(data)))
			b.ResetTimer()
			for range b.N {
				run()
			}
		})
	}
}
