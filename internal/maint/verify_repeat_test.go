package maint

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
)

func TestRepeatedManifestValidation(t *testing.T) {
	r := setup(t)
	pack := r.chunks(t, "entry")
	pages := make([][]model.Entry, 32)
	for i := range pages {
		pages[i] = []model.Entry{r.file(fmt.Sprintf("file-%03d", i), "entry")}
	}
	first := pagedRestorePoint(t, r, []string{pack}, pages...)
	snap, err := engine.ReadSnapshot(t.Context(), r.s, r.v, first)
	if err != nil {
		t.Fatal(err)
	}
	snap.Entries = nil
	snap.ID = ""
	snap.Created = snap.Created.Add(time.Hour)
	second := r.commitSnapshot(t, snap)
	remote := &metadataReads{Store: r.s, gets: map[string]int{}, lists: map[string]int{}}
	cat, err := readCatalog(t.Context(), r.s, r.v, 2)
	if err != nil {
		t.Fatal(err)
	}
	samples := make(map[sampleKey]sample)
	committed := make(map[string]bool)
	if err = verifyCommitted(t.Context(), remote, r.v, cat, 1, committed, samples, true, nil, 9); err != nil {
		t.Fatal(err)
	}
	if manifestGets(remote) != 2*len(pages) || !committed[first] || !committed[second] || samples[sampleKey{"test", "tree"}].result.Snapshot != second {
		t.Fatalf("reads=%d snapshots=%v samples=%v", manifestGets(remote), committed, samples)
	}
	prior := []model.Snapshot{snap}
	if got, k, err := engine.RecheckPageSet(t.Context(), r.s, r.v, second, 3, prior); err != nil || k != 0 || got.ID != second {
		t.Fatalf("match %v %d %v", got.ID, k, err)
	}
	for _, change := range []func(*model.Snapshot){
		func(s *model.Snapshot) { s.Packs = nil },
		func(s *model.Snapshot) { s.Job = "another" },
		func(s *model.Snapshot) { s.Pages = slices.Clone(s.Pages); slices.Reverse(s.Pages) },
	} {
		other := snap
		change(&other)
		if _, k, err := engine.RecheckPageSet(t.Context(), r.s, r.v, second, 2, []model.Snapshot{other}); err != nil || k != -1 {
			t.Fatalf("different layout recognized: %d %v", k, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err = engine.RecheckPageSet(ctx, r.s, r.v, second, 3, prior); err == nil {
		t.Fatal("cancellation lost")
	}
	key := "pages/" + snap.Pages[2]
	if err = r.s.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, _, err = engine.RecheckPageSet(t.Context(), r.s, r.v, second, 3, prior); err == nil {
		t.Fatal("missing repeated page accepted")
	}
	wrong, err := r.v.Seal(key, []byte("different bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if err = r.s.PutNew(t.Context(), key, wrong); err != nil {
		t.Fatal(err)
	}
	if _, _, err = engine.RecheckPageSet(t.Context(), r.s, r.v, second, 3, prior); err == nil {
		t.Fatal("wrong repeated page accepted")
	}
}
