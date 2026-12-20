package engine

import (
	"fmt"
	"maps"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestReusedPagesDeferIndexesUntilLateMiss(t *testing.T) {
	f := setup(t)
	s := &indexBenchStore{objects: map[string][]byte{}}
	f.store = s
	f.opt.StreamManifest = true
	f.opt.Workers = 2
	want := make(map[string]string)
	var size int64
	add := func(name string) {
		t.Helper()
		write(t, filepath.Join(f.source, name), []byte(name))
		want["root/"+name] = name
		size += int64(len(name))
	}
	// Keep the total below the byte threshold and the final page short.
	// A later miss must consider the entries on previous pages as well.
	for i := range entriesPerPage + 16 {
		add(fmt.Sprintf("file-%05d", i))
	}
	first, _ := f.backup(t)
	if len(first.Pages) < 2 || first.OmittedEntries() != 0 {
		t.Fatal("expected a complete multi-page baseline")
	}

	// Simulate another writer. The last foreign pack also contains a second
	// chunk, so writing the late file alone cannot match its pack ID.
	const backlog = deferIndexThreshold + 2
	const late = "zzz-last"
	var foreign string
	for i := range backlog {
		data := []byte(fmt.Sprintf("foreign-%d", i))
		chunks := map[string][]byte{f.vault.ID("chunk", data): data}
		if i == backlog-1 {
			chunks[f.vault.ID("chunk", []byte(late))] = []byte(late)
		}
		id, err := WritePack(t.Context(), s, f.vault, chunks)
		if err != nil {
			t.Fatal(err)
		}
		foreign = id
	}

	for _, step := range []struct {
		name    string
		imports int
	}{{"unchanged", 0}, {"late miss", backlog}} {
		if step.imports > 0 {
			add(late)
		}
		s.indexGets = 0
		imported := 0
		committing := false
		var beforeCommit int64
		// The last (possibly speculative) batch need not have reported yet.
		const pastFirstPage = entriesPerPage - smallBatchSize
		f.opt.BeforeCommit = func() { committing = true }
		f.opt.Progress = func(st model.Stats) {
			if st.NewBytes != 0 || st.PendingPackBytes != 0 || st.UploadedBytes != 0 || st.ProcessedBytes != st.ReusedBytes {
				t.Fatalf("%s: provisional counters leaked: %+v", step.name, st)
			}
			if !committing {
				beforeCommit = st.Files
			}
		}
		f.opt.CacheProgress = func(done, total int) {
			if total > 0 && (beforeCommit < pastFirstPage || total != step.imports) {
				t.Fatalf("%s: unexpected sync %d/%d after %d files", step.name, done, total, beforeCommit)
			}
			imported = done
		}
		point, st := f.backup(t)
		if !committing || beforeCommit < pastFirstPage || imported != step.imports || s.indexGets != int64(step.imports) {
			t.Fatalf("%s: progress %d files, imports %d, index GETs %d", step.name, beforeCommit, imported, s.indexGets)
		}
		if st.Files != int64(len(want)) || st.ReusedBytes != size || st.ProcessedBytes != size || st.UploadedBytes != 0 || st.NewBytes != 0 {
			t.Fatalf("%s: unexpected reuse: %+v", step.name, st)
		}

		snap, err := ReadSnapshot(t.Context(), s, f.vault, point.ID)
		if err != nil || len(snap.Pages) < 2 || snap.OmittedEntries() != 0 {
			t.Fatalf("%s: reading pages: %v, %d pages, %d omissions", step.name, err, len(snap.Pages), snap.OmittedEntries())
		}
		packs := make([]map[string][]byte, len(snap.Packs))
		for i, id := range snap.Packs {
			packs[i], err = ReadPack(t.Context(), s, f.vault, id)
			if err != nil {
				t.Fatal(err)
			}
		}
		missing := maps.Clone(want)
		for _, e := range snap.Entries {
			if e.Kind == "dir" {
				continue
			}
			data, ok := missing[e.Path]
			if !ok || len(e.Chunks) != 1 || len(e.PackRefs) != 1 || e.PackRefs[0] >= uint32(len(packs)) {
				t.Fatalf("%s: unexpected entry %+v", step.name, e)
			}
			ref := e.PackRefs[0]
			if string(packs[ref][e.Chunks[0]]) != data || data == late && snap.Packs[ref] != foreign {
				t.Fatalf("%s: wrong content or pack for %s", step.name, e.Path)
			}
			delete(missing, e.Path)
		}
		if len(missing) != 0 {
			t.Fatalf("%s: %d missing files", step.name, len(missing))
		}
	}
}
