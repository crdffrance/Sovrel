package maint

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
)

func TestVerifiedPageSelection(t *testing.T) {
	r := setup(t)
	pack := r.chunks(t, "first", "second", "third")
	file := func(body string) model.Entry { return r.file(body, body) }
	pages := [][]model.Entry{{file("first"), {Kind: "dir", Path: "empty"}}, {file("second"), file("third")}}
	id := pagedRestorePoint(t, r, []string{pack}, pages...)
	cat, err := readCatalog(t.Context(), r.s, r.v, 2)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"first", "second", "third", "first"} {
		sel := make(map[sampleKey]sample)
		if err := verifyCommitted(t.Context(), r.s, r.v, cat, 4, map[string]bool{}, sel, true, nil, int64(i)); err != nil {
			t.Fatal(err)
		}
		chosen := sel[sampleKey{"test", "tree"}]
		if chosen.result.Snapshot != id || chosen.result.Partial || chosen.result.Skipped || len(chosen.entry.Chunks) != 1 || chosen.entry.Chunks[0] != file(want).Chunks[0] {
			t.Fatalf("day=%d sample=%+v", i, chosen)
		}
	}
	// A failure outside the sample is still fatal.
	invalid := file("third")
	invalid.Size++
	pagedRestorePoint(t, r, []string{pack}, []model.Entry{file("second")}, []model.Entry{invalid})
	if err := Verify(t.Context(), r.s, r.v, filepath.Join(r.dir, "verify"), 30, true); err == nil {
		t.Fatal("unselected size mismatch accepted")
	}
}

func TestVerifyVolume(t *testing.T) {
	raw := os.Getenv("SOVREL_VERIFY_ENTRIES")
	if raw == "" {
		t.Skip("opt in with SOVREL_VERIFY_ENTRIES")
	}
	count, err := strconv.Atoi(raw)
	if err != nil || count <= 0 || count > 10000000 {
		t.Fatal("invalid fixture size")
	}
	r := setup(t)
	ctx := t.Context()
	snap := model.Snapshot{Host: "host", Job: "tree", Version: 2, Created: time.Now().UTC()}
	const width = 8192
	for i := 0; i < count; i += width {
		n := min(width, count-i)
		entries := make([]model.Entry, n)
		chunks := make(map[string][]byte, n)
		for j := range entries {
			name := fmt.Sprintf("%032d", i+j)
			entries[j] = r.file(name, name)
			entries[j].PackRefs = []uint32{uint32(len(snap.Packs))}
			chunks[entries[j].Chunks[0]] = []byte(name)
		}
		pack, err := engine.WritePack(ctx, r.s, r.v, chunks)
		if err != nil {
			t.Fatal(err)
		}
		snap.Packs = append(snap.Packs, pack)
		data, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		frame := append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(data))), data...)
		id := r.v.ID("manifest-page", frame)
		key := "pages/" + id
		sealed, err := r.v.Seal(key, frame)
		if err != nil {
			t.Fatal(err)
		}
		if err = r.s.PutNew(ctx, key, sealed); err != nil {
			t.Fatal(err)
		}
		snap.Pages = append(snap.Pages, id)
		if i%(width*128) == 0 {
			t.Logf("fixture entries=%d", i+n)
		}
	}
	for range 3 {
		r.commitSnapshot(t, snap)
		snap.Created = snap.Created.Add(-time.Hour)
	}
	runtime.GC()
	start := time.Now()
	var restored bool
	var done int
	if err := VerifyWithRestoreTest(ctx, r.s, r.v, filepath.Join(r.dir, "cache"), 30, true, func(n, total int) { done = n }, func(result RestoreTestResult) { restored = !result.Skipped && !result.Partial && result.Bytes == 32 }, 4); err != nil {
		t.Fatal(err)
	}
	if !restored || done != len(snap.Packs) {
		t.Fatalf("sample=%v done=%d packs=%d", restored, done, len(snap.Packs))
	}
	t.Logf("verified three snapshots of %d entries and %d packs with restore check in %s", count, done, time.Since(start))
}
