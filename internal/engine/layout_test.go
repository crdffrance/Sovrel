package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

type remoteLayoutStore struct{ *pageHintStore }

func (*remoteLayoutStore) StableManifestPages() bool { return true }

func TestRemoteLayoutInsertion(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-page tree")
	}
	f := setup(t)
	f.store = &remoteLayoutStore{&pageHintStore{indexBenchStore: &indexBenchStore{objects: map[string][]byte{}}, hint: false}}
	f.opt.StreamManifest = true
	f.opt.Workers = 4
	const count = entriesPerPage*2 + 128
	for i := range count {
		name := fmt.Sprintf("%05d", i)
		write(t, filepath.Join(f.source, name), []byte(name))
	}
	first, _ := f.backup(t)
	before := f.store.(*remoteLayoutStore).puts
	same, _ := f.backup(t)
	if !slices.Equal(first.Pages, same.Pages) || f.store.(*remoteLayoutStore).puts-before != 2 {
		t.Fatal("warm run rewrote immutable pages")
	}
	// A layout hit is only a prediction. A missing page must still
	// be conditionally re-created and verified before the next commit.
	store := f.store.(*remoteLayoutStore)
	delete(store.objects, "pages/"+same.Pages[1])
	before = store.puts
	repaired, _ := f.backup(t)
	if !slices.Equal(same.Pages, repaired.Pages) || store.puts-before != 3 || len(store.objects["pages/"+same.Pages[1]]) == 0 {
		t.Fatal("missing predicted page was not repaired")
	}
	write(t, filepath.Join(f.source, "-new"), []byte("inserted"))
	next, stats := f.backup(t)
	if len(next.Pages) != 3 || len(first.Pages) != 3 || first.Pages[1] != next.Pages[1] || first.Pages[2] != next.Pages[2] || first.Pages[0] == next.Pages[0] {
		t.Fatalf("expected two stable pages: %v vs %v", first.Pages, next.Pages)
	}
	t.Logf("insertion uploaded %d metadata bytes", stats.MetadataBytes)
	for i, s := range []model.Snapshot{first, next} {
		entries := 0
		err := VisitSnapshotEntries(t.Context(), f.store, f.vault, s.ID, func(page []model.Entry) error {
			for _, e := range page {
				if e.Kind != "file" {
					continue
				}
				entries++
				if len(e.Chunks) != 1 || len(e.PackRefs) != 1 || int(e.PackRefs[0]) >= len(s.Packs) {
					t.Fatal("missing reference", e.Path)
				}
				if e.Chunks[0] != f.vault.ID("chunk", []byte(filepath.Base(e.Path))) && (filepath.Base(e.Path) != "-new" || e.Chunks[0] != f.vault.ID("chunk", []byte("inserted"))) {
					t.Fatal("bad chunk")
				}
			}
			return nil
		})
		if err != nil || entries != count+i {
			t.Fatal(err, entries)
		}
	}
}

func TestDirectoryPlacementAfterTailDeletion(t *testing.T) {
	b := writer{layout: &pagePlacement{}}
	b.snap.Entries = make([]model.Entry, entriesPerPage*7/8)
	b.snap.Entries[len(b.snap.Entries)-1].Path = "docs/a/z"
	if !b.beforeDirectory("docs/b") {
		t.Fatal("no directory cut")
	}
	old := b.layout.next
	b.layout = &pagePlacement{previous: map[[16]byte]bool{old.Ends[0]: true}, directories: map[[16]byte]bool{old.Directories[0]: true}}
	b.snap.Entries = b.snap.Entries[:len(b.snap.Entries)-1]
	if b.beforeDirectory("docs/other") || !b.beforeDirectory("docs/b") {
		t.Fatal("lost start after deletion")
	}
	b.snap.Entries = nil
	if b.beforeDirectory("docs/b") || len(b.layout.next.Directories) != 2 {
		t.Fatal("lost adjacent boundary")
	}
	b.snap.Entries = make([]model.Entry, 3)
	if b.beforeDirectory("docs/b") {
		t.Fatal("fragmented short page")
	}
}

func TestRemoteLayoutDeletedBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-page tree")
	}
	f := setup(t)
	f.store = &remoteLayoutStore{&pageHintStore{indexBenchStore: &indexBenchStore{objects: map[string][]byte{}}}}
	f.opt.StreamManifest = true
	f.opt.Workers = 4
	for _, dir := range []string{"a", "b", "c", "d", "e"} {
		for i := range 3650 {
			name := fmt.Sprintf("%s/%04d", dir, i)
			write(t, filepath.Join(f.source, name), []byte(name))
		}
	}
	first, _ := f.backup(t)
	same, _ := f.backup(t)
	if len(first.Pages) != 3 || !slices.Equal(first.Pages, same.Pages) {
		t.Fatal("unstable placement")
	}
	if err := os.Remove(filepath.Join(f.source, "b", "3649")); err != nil {
		t.Fatal(err)
	}
	next, st := f.backup(t)
	if len(next.Pages) != 3 || next.Pages[0] == first.Pages[0] || !slices.Equal(first.Pages[1:], next.Pages[1:]) {
		t.Fatalf("unrelated directory pages rewritten %v %v", first.Pages, next.Pages)
	}
	t.Logf("boundary deletion uploaded %d metadata bytes", st.MetadataBytes)
}

func TestRemoteLayoutResyncAfterLargeInsertion(t *testing.T) {
	b := writer{layout: &pagePlacement{}}
	b.snap.Entries = make([]model.Entry, entriesPerPage)
	if !b.beforeDirectory("b") {
		t.Fatal("missing cold cut")
	}
	p := b.layout.next
	b.layout = &pagePlacement{previous: map[[16]byte]bool{p.Ends[0]: true}, directories: map[[16]byte]bool{p.Directories[0]: true}}
	if !b.endPage("unexpected-end") {
		t.Fatal("page did not overflow")
	}
	b.snap.Entries = b.snap.Entries[:entriesPerPage/8-1]
	if b.beforeDirectory("b") {
		t.Fatal("tiny fragment")
	}
	b.snap.Entries = b.snap.Entries[:entriesPerPage/8]
	if b.beforeDirectory("a") || !b.beforeDirectory("b") || b.beforeDirectory("b") {
		t.Fatal("expected one recovery cut")
	}
}
