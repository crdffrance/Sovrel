package maint

import (
	"os"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestRestoreTreeSelectionDensity(t *testing.T) {
	r := setup(t)
	file := func(path string) model.Entry {
		e := r.file(path, "value")
		e.PackRefs = []uint32{0}
		return e
	}
	link := func(path, target string) model.Entry {
		return model.Entry{Path: path, Kind: "hardlink", Target: target}
	}
	id := pagedRestorePoint(t, r, []string{r.chunks(t, "value")},
		[]model.Entry{file("a"), file("b"), file("c")},
		[]model.Entry{file("d"), link("alias", "a"), file("e")},
		[]model.Entry{link("other", "d"), file("f")})
	for _, tc := range []struct {
		name                string
		selection, expected []string
		pages               int
	}{
		{"all", []string{"a", "b", "c", "d", "e", "f", "alias", "other"}, []string{"a", "b", "c", "d", "e", "f", "alias", "other"}, 3},
		{"broad", []string{"b", "c", "d", "e", "alias"}, []string{"a", "b", "c", "d", "e", "alias"}, 4},
		{"sparse", []string{"alias"}, []string{"a", "alias"}, 4},
		{"target included", []string{"a", "alias"}, []string{"a", "alias"}, 3},
		{"empty", []string{"unknown"}, nil, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
			_, entries, err := readRestoreTree(t.Context(), remote, r.v, id, 2, true, restoreMatcher(tc.selection))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(tc.expected) || manifestGets(remote) != tc.pages {
				t.Fatalf("entries %d, pages %d", len(entries), manifestGets(remote))
			}
			for _, name := range tc.expected {
				e := entries[name]
				if e == nil || e.Path != name || e.Kind == "file" && (len(e.Chunks) != 1 || len(e.PackRefs) != 1) {
					t.Fatalf("invalid selected entry %s: %+v", name, e)
				}
			}
		})
	}
}

func TestRestoreDrillPagedSelection(t *testing.T) {
	r := setup(t)
	a, b := r.file("a", "value"), r.file("b", "value")
	a.PackRefs = []uint32{0}
	b.PackRefs = []uint32{0}
	pagedRestorePoint(t, r, []string{r.chunks(t, "value")}, []model.Entry{a}, []model.Entry{b})
	remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
	cache := t.TempDir()
	if err := RestoreDrill(t.Context(), remote, r.v, cache, "test", []model.Job{{Name: "tree"}}, 2, nil, nil); err != nil {
		t.Fatal(err)
	}
	if manifestGets(remote) != 2 || remote.lists["indexes/"] != 0 {
		t.Fatalf("unexpected reads: pages=%d indexes listed=%d", manifestGets(remote), remote.lists["indexes/"])
	}
	if files, err := os.ReadDir(cache); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}
