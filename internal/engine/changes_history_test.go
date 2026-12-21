package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

// The normal map remains the reference for comparison, including how a
// repeated path digest consumes the most recently stored content once.
func TestChangeHistoryLookup(t *testing.T) {
	var x changeIndex
	x.load(nil)
	for _, n := range []uint64{0, 2 * changePageRows, math.MaxUint32 + 1, math.MaxUint64} {
		x.prepareHistory(n)
		if x.history != nil {
			t.Fatalf("allocated compact index for %d", n)
		}
	}
	const n = 2*changePageRows + 700
	x.prepareHistory(n)
	if x.history == nil {
		t.Fatal("expected compact index")
	}
	reference := make(map[uint64]uint64, n)
	for i := 0; i < n; i += changePageRows {
		var page []byte
		for j := i; j < min(i+changePageRows, n); j++ {
			key := uint64(j)
			if j%19 == 0 {
				key = 0
			}
			if j%31 == 0 {
				key = math.MaxUint64
			}
			reference[key] = uint64(j)
			page = binary.LittleEndian.AppendUint64(page, key)
			page = binary.LittleEndian.AppendUint64(page, uint64(j))
			page = binary.LittleEndian.AppendUint64(page, 37)
		}
		x.indexHistoryPage(page)
	}
	if x.extensions[37] != -n || x.missingFiles() != len(reference) {
		t.Fatalf("incorrect initial counts %d %d", x.extensions[37], x.missingFiles())
	}
	rng := rand.New(rand.NewPCG(123, 456))
	for _, i := range rng.Perm(n + 512) {
		key := uint64(i)
		if i == n {
			key = math.MaxUint64
		}
		expected, found := reference[key]
		for _, consume := range []bool{false, true} {
			actual, ok := x.previousFile(key, consume)
			if actual != expected || ok != found {
				t.Fatalf("path %d consume=%t got %x %t want %x %t", key, consume, actual, ok, expected, found)
			}
			if consume {
				delete(reference, key)
			}
			if x.missingFiles() != len(reference) {
				t.Fatalf("incorrect remaining count %d want %d", x.missingFiles(), len(reference))
			}
		}
	}
	if x.missingFiles() != 0 || x.history.heads != nil {
		t.Fatal("lookup table retained after draining")
	}
	for _, p := range x.history.pages {
		if p.live != 0 || p.data != nil {
			t.Fatal("obsolete previous page retained")
		}
	}
}

func TestChangeHistoryAuthenticatedRoundTrip(t *testing.T) {
	const n = 2*changePageRows + 304
	w := newChangeWriter(t)
	scanChangeRows(t, w, n, "")
	changeSave(t, w)
	changeReload(t, w, true)
	x := w.changes
	if x.history == nil || x.missingFiles() != n {
		t.Fatal("paged index was not loaded")
	}
	page := x.history.pages[0].data
	for i := range n {
		e := model.Entry{Kind: "file", Path: strconv.Itoa(i)}
		if i%100 == 99 {
			e.Chunks = []string{"changed"}
		}
		x.add(e)
	}
	if x.missingFiles() != 0 || x.added != 0 || x.changed != n/100 || x.warning() != "" {
		t.Fatalf("wrong comparison %d %d %d", x.missingFiles(), x.added, x.changed)
	}
	if &page[0] != &x.pages[1][0] {
		t.Fatal("released baseline page not reused")
	}
	changeSave(t, w)
	changeReload(t, w, true)
	y := w.changes
	for i := range n {
		e := model.Entry{Kind: "file", Path: strconv.Itoa(i)}
		if i%100 == 99 {
			e.Chunks = []string{"changed"}
		}
		y.add(e)
	}
	if y.missingFiles() != 0 || y.added != 0 || y.changed != 0 || y.warning() != "" {
		t.Fatalf("patch changes were lost: %d %d %d", y.missingFiles(), y.added, y.changed)
	}
	if !bytes.Equal(x.rows, y.rows) || !slices.EqualFunc(x.pages, y.pages, bytes.Equal) {
		t.Fatal("row order or content changed after page recycling")
	}
	if _, err := w.cache.db.Exec("UPDATE change_pages SET data=x'00' WHERE part=1"); err != nil {
		t.Fatal(err)
	}
	changeReload(t, w, false)
}

// Compare the whole previous-baseline ingestion, lookup and replacement
// sequence. Clone each input once for both paths, as when a page opens.
func BenchmarkChangeHistory(b *testing.B) {
	const n = 1 << 20
	chunk := strings.Repeat("ab", 32)
	name := func(i int) string { return strconv.Itoa(i) + ".json.gz" }
	rows := make([]byte, 0, n*24)
	for i := range n {
		rows = binary.LittleEndian.AppendUint64(rows, shortHash(name(i)))
		rows = binary.LittleEndian.AppendUint64(rows, shortHash(chunk))
		rows = binary.LittleEndian.AppendUint64(rows, shortHash(".gz"))
	}
	for _, compact := range []bool{false, true} {
		b.Run(fmt.Sprintf("paged=%t", compact), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				var x changeIndex
				x.load(nil)
				if compact {
					x.prepareHistory(n)
				}
				for off := 0; off < len(rows); off += changePageSize {
					data := bytes.Clone(rows[off : off+changePageSize])
					if compact {
						x.indexHistoryPage(data)
					} else {
						x.loadRows(data)
					}
				}
				x.count = n
				x.rows = make([]byte, 0, changePageSize)
				for i := range n {
					x.add(model.Entry{Kind: "file", Path: name(i), Chunks: []string{chunk}})
				}
				if x.missingFiles() != 0 || x.added != 0 || x.changed != 0 {
					b.Fatal("inconsistent comparison")
				}
			}
		})
	}
}

func TestChangeHistorySparseDeletion(t *testing.T) {
	var x changeIndex
	x.load(nil)
	x.prepareHistory(3 * changePageRows)
	page := make([]byte, 0, changePageSize)
	for i := range changePageRows {
		key := uint64(i)
		if i%100 == 99 {
			key = 0
		}
		page = binary.LittleEndian.AppendUint64(page, key)
		page = binary.LittleEndian.AppendUint64(page, uint64(i))
		page = binary.LittleEndian.AppendUint64(page, 123)
	}
	x.indexHistoryPage(page)
	var tail []byte
	for i := range 4000 {
		tail = binary.LittleEndian.AppendUint64(tail, uint64(i+changePageRows))
		tail = binary.LittleEndian.AppendUint64(tail, uint64(i))
		tail = binary.LittleEndian.AppendUint64(tail, 4)
	}
	x.indexHistoryPage(tail)
	left := 0
	for i := range changePageRows {
		if i%100 == 99 {
			continue
		}
		if i%23 == 0 {
			left++
			continue
		}
		if got, ok := x.previousFile(uint64(i), true); !ok || got != uint64(i) {
			t.Fatalf("missing row %d", i)
		}
	}
	if x.history.sparse != 1 {
		t.Fatal("sparse page not identified")
	}
	next := x.history.nextRows()
	if &next[:1][0] != &page[0] || len(x.history.pages[0].data) != left*24 {
		t.Fatal("sparse page not released")
	}
	clear(next[:cap(next)])
	for i := range changePageRows + 4000 {
		want := i >= changePageRows || i%23 == 0 && i%100 != 99
		expected := uint64(i % changePageRows)
		if i == 0 {
			expected = changePageRows/100*100 - 1
		}
		got, ok := x.previousFile(uint64(i), true)
		if ok != want || ok && got != expected {
			t.Fatalf("lookup %d after compacting got %d,%t want %d,%t", i, got, ok, expected, want)
		}
	}
	if x.missingFiles() != 0 {
		t.Fatal("retained entries after consuming all paths")
	}
}

func TestChangeHistoryWarnings(t *testing.T) {
	var seed changeIndex
	seed.load(nil)
	for i := range 200 {
		seed.add(model.Entry{Kind: "file", Path: fmt.Sprintf("a/%d.txt", i), Chunks: []string{"old"}})
	}
	for _, reason := range []string{"suffix", "entropy", "disappeared", "notes", "safe"} {
		t.Run(reason, func(t *testing.T) {
			var ref, compact changeIndex
			ref.load(seed.rows)
			compact.load(nil)
			compact.prepareHistory(3 * changePageRows)
			compact.history.heads = make([]byte, 4) // exercise internal and head removal in a single bucket
			compact.count = 200
			compact.indexHistoryPage(bytes.Clone(seed.rows))
			for i := 199; i >= 0; i-- {
				entry := model.Entry{Kind: "file", Path: fmt.Sprintf("a/%d.txt", i), Size: 100, Chunks: []string{"old"}}
				if i < 40 {
					switch reason {
					case "suffix":
						entry.Path += ".changed"
						entry.Chunks[0] = "changed"
					case "notes":
						entry.Path = fmt.Sprintf("a/%d/help.txt", i)
						entry.Chunks[0] = "changed"
					case "entropy":
						entry.Chunks[0] = "changed"
						ref.random = true
						compact.random = true
					}
				}
				if reason == "disappeared" && i < 100 {
					continue
				}
				ref.add(entry)
				compact.add(entry)
			}
			if ref.warning() != compact.warning() || (ref.warning() == "") != (reason == "safe") || ref.missingFiles() != compact.missingFiles() || ref.changed != compact.changed || ref.added != compact.added || !bytes.Equal(ref.rows, compact.rows) {
				t.Fatalf("map reported %q, compact index reported %q", ref.warning(), compact.warning())
			}
		})
	}
}

func TestChangeHistorySuffixConsistency(t *testing.T) {
	var x changeIndex
	for _, s := range []string{"", ".gz", ".gz", "", ".GZ", ".É", ".é", ".TXT", ".txt", ".TxT", ".gz"} {
		if got, want := x.extensionDigest(s), shortHash(strings.ToLower(s)); got != want {
			t.Fatalf("extension digest for %q: %x want %x", s, got, want)
		}
	}
}

func TestChangeHistoryDigestCompatibility(t *testing.T) {
	for _, n := range []int{0, 31, 32, 33, 55, 56, 63, 64, 65, 191, 192, 193, 4096} {
		input := strings.Repeat("x", n)
		d := sha256.Sum256([]byte(input))
		if shortHash(input) != binary.LittleEndian.Uint64(d[:]) {
			t.Fatalf("digest changed for %d bytes", n)
		}
	}
}
