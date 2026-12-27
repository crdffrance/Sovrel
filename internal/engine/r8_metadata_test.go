package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestIndexCanonicalEncoding(t *testing.T) {
	f := setup(t)
	chunks := map[string][]byte{}
	for i := range maxItems {
		b := []byte(fmt.Sprintf("test-value-%d", i))
		chunks[f.vault.ID("chunk", b)] = b
	}
	var ids []string
	_, m, _, err := encodePackIndex(f.vault, chunks, "auto", &ids)
	if err != nil {
		t.Fatal(err)
	}
	standard, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(standard, orderedIndex(ids, m)) {
		t.Fatal("changed the index representation")
	}
	for _, codec := range []string{"auto", indexCompression} {
		raw, _, err := frame(standard, codec)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := unframe(raw, 2<<20)
		if err != nil {
			t.Fatal(err)
		}
		read, err := decodeIndex(plain)
		if err != nil || !maps.Equal(read, m) {
			t.Fatal(codec, err)
		}
		t.Log(codec, len(raw))
	}
}

func TestAutomaticPageContentHint(t *testing.T) {
	f := setup(t)
	s := &pageHintStore{indexBenchStore: &indexBenchStore{objects: make(map[string][]byte)}}
	w := &writer{s: s, v: f.vault, opt: f.opt, layout: &pagePlacement{wide: true}}
	w.opt.Compression = "auto"
	rows := make([]model.Entry, 2048)
	for i := range rows {
		rows[i] = model.Entry{Kind: "file", Size: 9, Path: fmt.Sprintf("data/files-%08d", i), Chunks: []string{f.vault.ID("chunk", []byte(fmt.Sprint(i)))}, PackRefs: []uint32{1}, Mtime: time.Unix(1, int64(i)).UTC()}
	}
	publish := func() pageResult { return w.publishPage(t.Context(), rows) }
	first := publish()
	if first.err != nil || first.content == "" || first.up == 0 {
		t.Fatal(first)
	}
	w.layout.wide = false
	w.layout.priorContents = map[string]string{first.content: first.id}
	same := publish()
	if same.err != nil || same.id != first.id || same.up != 0 || same.down != first.down || s.puts != 1 || s.gets != 2 {
		t.Fatal(same)
	}
	rows[3].Mode = 0600
	changed := publish()
	if changed.err != nil || changed.id == same.id {
		t.Fatal(changed)
	}
	// A mismatched hint can never substitute another valid page.
	w.layout.priorContents[changed.content] = first.id
	next := publish()
	if next.err != nil || next.id != changed.id {
		t.Fatal(next)
	}
	w.layout.priorContents[changed.content] = changed.id
	key := "pages/" + changed.id
	cipher := s.objects[key]
	delete(s.objects, key)
	if r := publish(); r.err != nil || r.up == 0 || r.id != changed.id {
		t.Fatal("not repaired", r)
	}
	s.objects[key] = slices.Clone(cipher)
	s.objects[key][len(cipher)-1] ^= 1
	if r := publish(); r.err == nil {
		t.Fatal("corrupt readback accepted")
	}
}

func TestDecodedPageSliceIsolation(t *testing.T) {
	entries := make([]model.Entry, 400)
	for i := range entries {
		entries[i] = restoreRecord()
		entries[i].PackRefs[0] = uint32(i)
		entries[i].Chunks[0] = fmt.Sprintf("%064x", i)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	read, err := decodePage(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	for i := range read {
		if cap(read[i].Chunks) != 1 || cap(read[i].PackRefs) != 1 || read[i].Chunks[0] != entries[i].Chunks[0] || read[i].PackRefs[0] != uint32(i) {
			t.Fatal(i)
		}
		read[i].Chunks = append(read[i].Chunks, "appended")
		read[i].PackRefs = append(read[i].PackRefs, 1234)
	}
}

func TestDirectPageRequiresEveryStamp(t *testing.T) {
	name := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(name, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	st := stamp(info)
	if st.Inode == 0 {
		t.Skip("requires opened handle on this platform")
	}
	items := make([]sourceItem, smallBatchSize)
	reads := make([]smallRead, len(items))
	c := cache{livePacks: map[string]bool{"checked": true}}
	p := hintPage{rows: make([]hintRow, len(items)), raw: make([]byte, len(items)*hintRecordBytes)}
	for j := range items {
		items[j] = sourceItem{Info: info, Entry: model.Entry{Kind: "file", Size: info.Size()}}
		reads[j].key = fmt.Sprintf("%064x", j)
		p.raw[j*hintRecordBytes+31] = byte(j)
		p.rows[j] = hintRow{file: cachedFile{Stat: st, Chunks: []string{"chunk"}}, pack: "checked"}
	}
	if !p.matchesBatch(&c, items, reads) {
		t.Fatal("did not match complete batch")
	}
	for _, f := range []func(*sourceItem, *smallRead, *hintRow){
		func(i *sourceItem, _ *smallRead, _ *hintRow) { i.Cautious = true },
		func(i *sourceItem, _ *smallRead, _ *hintRow) { i.Cloud = true },
		func(i *sourceItem, _ *smallRead, _ *hintRow) { i.Entry.Size++ },
		func(_ *sourceItem, r *smallRead, _ *hintRow) { r.key = reads[1].key },
		func(_ *sourceItem, _ *smallRead, h *hintRow) { h.pack = "stale" },
		func(_ *sourceItem, _ *smallRead, h *hintRow) { h.file.Stat.Ctime++ },
		func(_ *sourceItem, _ *smallRead, h *hintRow) { h.file.Stat.Inode++ },
	} {
		i := len(items) - 1
		item, read, row := items[i], reads[i], p.rows[i]
		f(&items[i], &reads[i], &p.rows[i])
		if p.matchesBatch(&c, items, reads) {
			t.Fatal("partial match accepted")
		}
		items[i], reads[i], p.rows[i] = item, read, row
	}
}
