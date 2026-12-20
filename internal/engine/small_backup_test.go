package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

// Each pack is unrelated except for one known payload. Do not populate the
// local cache when seeding the repository.
func coldFileJob(t *testing.T) (*fixture, *indexBenchStore, string) {
	t.Helper()
	f := setup(t)
	s := &indexBenchStore{objects: map[string][]byte{}}
	f.store = s
	f.opt.StreamManifest = true
	var last string
	for i := range deferIndexThreshold + 2 {
		data := []byte(fmt.Sprintf("payload-%d", i))
		id, err := WritePack(t.Context(), s, f.vault, map[string][]byte{f.vault.ID("chunk", data): data})
		if err != nil {
			t.Fatal(err)
		}
		last = id
	}
	s.gets, s.indexGets, s.puts = 0, 0, 0
	return f, s, last
}

func TestSmallBackupDefersColdIndexes(t *testing.T) {
	f, s, _ := coldFileJob(t)
	data := []byte("15 2 * * * /example\n")
	write(t, filepath.Join(f.source, "root"), data)
	var messages []string
	f.opt.Info = func(message string) { messages = append(messages, message) }
	f.opt.CacheProgress = func(done, total int) { t.Fatalf("unnecessary import %d/%d", done, total) }
	snap, st := f.backup(t)
	if st.UploadedBytes == 0 || st.VerifiedBytes < st.UploadedBytes || st.Files != 1 || s.indexGets != 1 || !strings.Contains(strings.Join(messages, " "), "Small backup") {
		t.Fatal(st, s.indexGets, messages)
	}
	first, err := ReadSnapshot(t.Context(), s, f.vault, snap.ID)
	if err != nil || len(first.Packs) != 1 {
		t.Fatal(err, first.Packs)
	}
	chunks, err := ReadPack(t.Context(), s, f.vault, first.Packs[0])
	if err != nil || !bytes.Equal(chunks[f.vault.ID("chunk", data)], data) {
		t.Fatal("wrong content", err)
	}
	_, st = f.backup(t)
	if s.indexGets != 1 || st.UploadedBytes != 0 || st.ReusedBytes != int64(len(data)) {
		t.Fatal(s.indexGets, st)
	}
	// A stale local hint must never reference a pack no longer on the store.
	delete(s.objects, "packs/"+first.Packs[0])
	delete(s.objects, "indexes/"+first.Packs[0])
	_, st = f.backup(t)
	if st.UploadedBytes == 0 || st.ReusedBytes != 0 || s.indexGets != 2 {
		t.Fatal("stale hint reused", st)
	}
}

func TestSmallBackupChecksRemoteIntegrity(t *testing.T) {
	for _, scenario := range []string{"same-pack", "repair", "missing-pack", "bad-pack", "bad-index", "bad-repair"} {
		t.Run(scenario, func(t *testing.T) {
			f, s, id := coldFileJob(t)
			data := []byte(fmt.Sprintf("payload-%d", deferIndexThreshold+1))
			write(t, filepath.Join(f.source, "same"), data)
			switch scenario {
			case "missing-pack":
				delete(s.objects, "packs/"+id)
			case "bad-index":
				s.objects["indexes/"+id][0] ^= 1
			case "bad-pack":
				s.objects["packs/"+id][0] ^= 1
			case "repair", "bad-repair":
				delete(s.objects, "indexes/"+id)
				if scenario == "bad-repair" {
					s.objects["packs/"+id][0] ^= 1
				}
			}
			snap, st, err := Backup(t.Context(), s, f.vault, f.opt, f.job)
			if scenario == "repair" || scenario == "same-pack" {
				if err != nil || st.ReusedBytes != int64(len(data)) || st.UploadedBytes != 0 || st.NewBytes != 0 || st.SavedBytes != 0 || st.VerifiedBytes == 0 || s.indexGets != 1 || snap.ID == "" {
					t.Fatal(st, err)
				}
				index, err := ReadIndex(t.Context(), s, f.vault, id)
				if err != nil || index[f.vault.ID("chunk", data)] != int64(len(data)) {
					t.Fatal(index, err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted damaged content")
			}
			if points, err := ListSnapshots(t.Context(), s, f.vault); err != nil || len(points) != 0 {
				t.Fatal(points, err)
			}
		})
	}
}

func TestSmallBackupEscalatesToFullDedup(t *testing.T) {
	for _, scenario := range []string{"entries", "bytes", "corrupt", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			f, s, last := coldFileJob(t)
			data := []byte("payload-0")
			count := smallBackupEntries + 2
			if scenario == "bytes" {
				data = bytes.Repeat([]byte{77}, smallFileLimit)
				count = smallBackupBytes/len(data) + 1
				if _, err := WritePack(t.Context(), s, f.vault, map[string][]byte{f.vault.ID("chunk", data): data}); err != nil {
					t.Fatal(err)
				}
			}
			for i := range count {
				write(t, filepath.Join(f.source, fmt.Sprintf("file%d", i)), data)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "corrupt" {
				s.objects["indexes/"+last][0] ^= 1
			}
			done := 0
			f.opt.CacheProgress = func(n, total int) {
				done = n
				if scenario == "cancel" && n == 2 {
					cancel()
				}
			}
			f.opt.Progress = func(st model.Stats) {
				if st.NewBytes != 0 || st.PendingPackBytes != 0 {
					t.Errorf("reported provisional counters %+v", st)
				}
			}
			point, st, err := Backup(ctx, s, f.vault, f.opt, f.job)
			if scenario == "corrupt" || scenario == "cancel" {
				if err == nil || scenario == "cancel" && !errors.Is(err, context.Canceled) {
					t.Fatal("expected import failure", err)
				}
				if points, err := ListSnapshots(t.Context(), s, f.vault); err != nil || len(points) != 0 {
					t.Fatal(points, err)
				}
				return
			}
			if err != nil || done <= deferIndexThreshold || st.NewBytes != 0 || st.UploadedBytes != 0 || st.ReusedBytes != int64(count*len(data)) || st.PendingPackBytes != 0 || st.ProcessedBytes != st.ReusedBytes {
				t.Fatal(done, st, err)
			}
			snap, err := ReadSnapshot(ctx, s, f.vault, point.ID)
			if err != nil || len(snap.Packs) != 1 {
				t.Fatal(snap.Packs, err)
			}
		})
	}
}

type requiredMirror struct{ *indexBenchStore }

var errMirrorUnavailable = errors.New("test mirror unavailable")

func (s requiredMirror) Ensure(context.Context, string) error { return errMirrorUnavailable }

func TestSmallBackupCannotSkipMirror(t *testing.T) {
	f, s, _ := coldFileJob(t)
	write(t, filepath.Join(f.source, "one"), []byte("tiny"))
	_, _, err := Backup(t.Context(), requiredMirror{s}, f.vault, f.opt, f.job)
	if !errors.Is(err, errMirrorUnavailable) || s.puts != 0 {
		t.Fatal(s.puts, err)
	}
}

func TestSmallBackupExistingIndexCompression(t *testing.T) {
	f, s, _ := coldFileJob(t)
	chunks := map[string][]byte{}
	for i := range 16 {
		payload := []byte(fmt.Sprintf("different line number %d", i))
		chunks[f.vault.ID("chunk", payload)] = payload
		write(t, filepath.Join(f.source, fmt.Sprintf("file%d", i)), payload)
	}
	ctx := t.Context()
	id, err := WritePack(ctx, s, f.vault, chunks)
	if err != nil {
		t.Fatal(err)
	}
	key := "indexes/" + id
	encoded, err := f.vault.Open(key, s.objects[key])
	if err != nil {
		t.Fatal(err)
	}
	plain, err := unframe(encoded, 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	reencode := func(content []byte) {
		raw, _, err := frame(content, "off")
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(raw, encoded) {
			// The automatic profile can choose either codec on short input.
			raw = fastEncoder.EncodeAll(content, raw[:5:5])
			raw[0] = 1
		}
		s.objects[key], err = f.vault.Seal(key, raw)
		if err != nil {
			t.Fatal(err)
		}
	}
	reencode(plain)
	original := bytes.Clone(s.objects[key])
	_, st := f.backup(t)
	if st.ReusedBytes != st.ProcessedBytes || st.UploadedBytes != 0 || !bytes.Equal(original, s.objects[key]) {
		t.Fatal(st)
	}
	f.opt.CacheDir = t.TempDir()
	reencode([]byte("{}"))
	if _, _, err := Backup(ctx, s, f.vault, f.opt, f.job); err == nil {
		t.Fatal("accepted different index contents")
	}
}
