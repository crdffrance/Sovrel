package maint

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

// Measure namespace validation independently of creating the point, opening
// data packs and syncing the destination. Include the first and last pages.
func TestSelectiveNamespaceScale(t *testing.T) {
	if os.Getenv("SOVREL_SELECTIVE_SCALE") != "1" {
		t.Skip("opt in with SOVREL_SELECTIVE_SCALE=1")
	}
	r := setup(t)
	const width = 8192
	const total = 128 * width
	item := r.file("", "payload")
	item.PackRefs = []uint32{0}
	pages := make([][]model.Entry, 0, total/width)
	for i := range total {
		if i%width == 0 {
			pages = append(pages, make([]model.Entry, width))
		}
		entry := item
		entry.Path = fmt.Sprintf("tree-%08d", i)
		pages[i/width][i%width] = entry
	}
	id := pagedRestorePoint(t, r, []string{r.chunks(t, "payload")}, pages...)
	for _, name := range []string{"tree-00000000", "tree-01048575", "tree-00555555"} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		_, entries, err := readRestoreTree(t.Context(), r.s, r.v, id, 4, true, restoreMatcher([]string{name}))
		elapsed := time.Since(start)
		runtime.ReadMemStats(&after)
		if err != nil || len(entries) != 1 || entries[name] == nil || len(entries[name].Chunks) != 1 || entries[name].Chunks[0] != item.Chunks[0] {
			t.Fatalf("invalid result for %q: %v", name, err)
		}
		t.Logf("namespace entries=%d time=%v allocated=%d allocations=%d", total, elapsed, after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs)
	}
}
