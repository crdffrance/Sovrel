package engine

import (
	"fmt"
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
