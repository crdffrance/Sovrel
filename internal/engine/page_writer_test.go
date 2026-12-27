package engine

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestPagePackReferences(t *testing.T) {
	packs := []string{"first", "second", "third"}
	c := &cache{
		livePacks: map[string]bool{"third": true},
		recent:    recentChunks{active: map[string]string{"c": "third"}},
	}
	w := writer{ctx: t.Context(), cache: c}
	hints := map[string]string{"a": "first", "b": "second"}
	entries := []model.Entry{
		{Kind: "dir"},
		{Kind: "file", Chunks: []string{"a"}},
		{Kind: "file", Chunks: []string{"b", "c", "a", "c"}},
		{Kind: "file"},
		{Kind: "file", Chunks: []string{"c"}},
	}
	if err := w.indexPage(entries, hints); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.snap.Packs, packs) {
		t.Fatal(w.snap.Packs)
	}
	want := [][]uint32{nil, {0}, {1, 2, 0, 2}, nil, {2}}
	for i := range entries {
		if !reflect.DeepEqual(entries[i].PackRefs, want[i]) {
			t.Fatalf("entry %d pack references: %v", i, entries[i].PackRefs)
		}
		// Appending to one file must not overwrite the next file's first reference.
		entries[i].PackRefs = append(entries[i].PackRefs, 99)
	}
}

// Measure only the writer's work between accepting a small file and handing
// the resulting page to the publisher. Both cases have verified locations,
// from either the previous backup's file hints or the current pack window.
func BenchmarkSmallFilePage(b *testing.B) {
	f := setup(b)
	_, ids := testIndex(b, f, entriesPerPage)
	pack := strings.Repeat("a", 64)
	locations := make(map[string]string, len(ids))
	entries := make([]model.Entry, len(ids))
	for i, id := range ids {
		locations[id] = pack
		entries[i] = model.Entry{Kind: "file", Path: fmt.Sprintf("root/item-%06d", i), Size: 2048, Chunks: []string{id}}
	}
	for _, warm := range []bool{false, true} {
		b.Run(fmt.Sprintf("warm=%t", warm), func(b *testing.B) {
			c := &cache{livePacks: map[string]bool{pack: true}}
			if warm {
				c.batchChunks = locations
			} else {
				c.recent.active = locations
			}
			results := make(chan packResult, 2)
			b.ReportAllocs()
			for b.Loop() {
				w := writer{ctx: b.Context(), cache: c, opt: model.Options{StreamManifest: true}, packResults: results}
				for _, e := range entries {
					if err := w.finishEntry(sourceItem{}, e); err != nil {
						b.Fatal(err)
					}
				}
				if err := w.indexPage(w.waitingPages[0].entries, w.waitingPages[0].hints); err != nil {
					b.Fatal(err)
				}
				if len(w.waitingPages[0].entries) != len(entries) || len(w.snap.Packs) != 1 || w.snap.Packs[0] != pack {
					b.Fatal("incomplete page")
				}
			}
		})
	}
}

func TestReusedPageStartsBeforeNextScan(t *testing.T) {
	f := setup(t)
	b := writer{ctx: t.Context(), cache: &cache{}, s: f.store, v: f.vault, opt: f.opt}
	b.startPacks(2)
	defer b.stopPacks()
	pack := strings.Repeat("b", 64)
	id := strings.Repeat("a", 64)
	for i := range 2 {
		if i == 0 {
			b.pageHints = map[string]string{}
		}
		if b.pageHints == nil || len(b.pageHints) != 0 {
			t.Fatal("expected reusable empty hint map")
		}
		b.pageHints[id] = pack
		b.snap.Entries = []model.Entry{{Kind: "file", Path: fmt.Sprintf("src/%d", i), Mode: 0600, Size: 7, Chunks: []string{id}}}
		if err := b.writePage(); err != nil {
			t.Fatal(err)
		}
		if len(b.waitingPages) != 0 || len(b.pageResults) == 0 || len(b.pageResults) > 2 {
			t.Fatal("unbounded or delayed readback")
		}
	}
	if err := b.finishPages(); err != nil || len(b.snap.Pages) != 2 || len(b.snap.Packs) != 1 || b.stats.VerifiedBytes == 0 {
		t.Fatal(err, b.stats)
	}
}

func TestAutomaticPageCompressionCompatibility(t *testing.T) {
	f := setup(t)
	b := writer{v: f.vault, opt: f.opt}
	data := []byte(strings.Repeat("a repeated manifest record for the short window\n", 6000))
	for _, profile := range []string{"off", "fast", "balanced", "auto"} {
		b.opt.Compression = profile
		standard, _, err := frame(data, profile)
		if err != nil {
			t.Fatal(err)
		}
		b.layout = &pagePlacement{tryLegacy: true, priorIDs: map[string]bool{b.v.ID("manifest-page", standard): true}}
		got, legacy, err := b.pageFrame(data)
		if err != nil || !slices.Equal(got, standard) || legacy != (profile == "auto") {
			t.Fatal(profile, legacy, err)
		}
		b.layout = &pagePlacement{}
		got, legacy, err = b.pageFrame(data)
		if err != nil || legacy || profile != "auto" && !slices.Equal(got, standard) {
			t.Fatal(profile, legacy, err)
		}
		decoded, err := unframe(got, len(data))
		if err != nil || !slices.Equal(decoded, data) {
			t.Fatal(profile, err)
		}
		if _, err := unframe(got, len(data)-1); err == nil {
			t.Fatal("ignored size bound")
		}
	}
}
