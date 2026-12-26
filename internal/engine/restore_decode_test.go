package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func restoreRecord() model.Entry {
	return model.Entry{
		Path: "photos/été.png", Kind: "file", Mode: 0644, UID: 1234, GID: 456,
		Mtime: time.Unix(1742109099, 123456789).UTC(), Size: 1024,
		Chunks: []string{strings.Repeat("1a", 32)}, PackRefs: []uint32{123},
	}
}

// Compare the whole decoded representation, including nil versus empty slices.
// The page length limit is applied after unmarshalling in the original reader.
func comparePageDecoder(t *testing.T, data []byte) {
	t.Helper()
	var want []model.Entry
	wantErr := json.Unmarshal(data, &want)
	got, err := decodePage(t.Context(), data)
	ok := wantErr == nil && len(want) > 0 && len(want) <= entriesPerPage
	if (err == nil) != ok || ok && !reflect.DeepEqual(got, want) {
		t.Fatalf("different page decoding for %.500q: old err %v, new err %v", data, wantErr, err)
	}
}

func TestRestorePageDecoding(t *testing.T) {
	e := restoreRecord()
	for _, stamp := range []time.Time{e.Mtime, {}, e.Mtime.In(time.FixedZone("test", 90*60))} {
		e.Mtime = stamp
		e.Mode, e.PackRefs[0] = math.MaxUint32, math.MaxUint32
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var got model.Entry
		if !decodeSingleChunk(raw, &got) {
			t.Fatalf("missed writer layout: %s", raw)
		}
		comparePageDecoder(t, append(append([]byte{'['}, raw...), ']'))
	}
	e = restoreRecord()
	mixed := []model.Entry{
		{Kind: "dir", Path: "photos"}, e, {Kind: "file", Path: "empty"},
		{Kind: "symlink", Path: "alias", Target: e.Path}, {Kind: "hardlink", Path: "copy", Target: e.Path},
		{Kind: "file", Path: "multi", Chunks: []string{"a", "b"}, PackRefs: []uint32{1, 2}},
	}
	for _, path := range []string{"name\\with/slash", "quote\"inside", "a\tb", "x<y", "x\u2028y"} {
		special := e
		special.Path = path
		mixed = append(mixed, special)
	}
	legacy := e
	legacy.PackRefs = nil
	mixed = append(mixed, legacy)
	metadata := e
	metadata.Attributes = map[string][]byte{"key": {1, 2, 3}}
	mixed = append(mixed, metadata, e)
	data, err := json.Marshal(mixed)
	if err != nil {
		t.Fatal(err)
	}
	comparePageDecoder(t, data)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := decodePage(cancelled, data); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	oversized := append([]byte{'['}, bytes.Repeat([]byte("{}, "), entriesPerPage)...)
	comparePageDecoder(t, append(oversized, []byte("{}]")...))
}

func TestRestorePageNoncanonicalRecords(t *testing.T) {
	record, err := json.Marshal(restoreRecord())
	if err != nil {
		t.Fatal(err)
	}
	stamp := restoreRecord().Mtime.Format(time.RFC3339Nano)
	for _, change := range [][2]string{
		{`"uid":1234,"gid":456`, `"gid":456,"uid":1234`},
		{`"uid":1234`, `"uid":1234,"UID":0`},
		{`"path":`, `"path":"old","path":`},
		{`"mode":420`, `"mode":420,"mode":null`},
		{`"kind":"file"`, `"kind":"file","kind":"dir"`},
		{`"kind":"file"`, `"kind":"file","kind":7`},
		{`"kind":"file"`, `"kind":"file","future":[null,{"k":true}]`},
		{`"mtime":`, `"mtime":"2000-01-01T00:00:00Z","mtime":`},
		{stamp, stamp + `","mtime":null,"ignored":"x`},
		{stamp, "2024-12-01T02:03:04.123456789-04:00"},
		{stamp, "2024-02-31T02:03:04Z"},
		{stamp, `2024-12-01\u005402:03:04Z`},
		{`"size":1024`, `"size":"1024"`},
		{`"pack_refs":[123]`, `"pack_refs":[123],"pack_refs":[]`},
	} {
		updated := strings.Replace(string(record), change[0], change[1], 1)
		if updated == string(record) {
			t.Fatalf("failed to construct fixture for %s", change[0])
		}
		// Adjacent ordinary records must decode independently of a fallback.
		comparePageDecoder(t, fmt.Appendf(nil, " [ %s, %s, %s ] ", record, updated, record))
	}
}

func FuzzRestorePageDecoding(f *testing.F) {
	data, err := json.Marshal([]model.Entry{restoreRecord()})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(data)
	for _, change := range [][2]string{
		{"123]", "4294967296]"}, {"123]", "2,3]"}, {"420,", "1e2,"},
		{"1234,", "-1,"}, {"1234,", "9223372036854775808,"}, {"456,", "00456,"},
		{"1024,", "null,"}, {"1024,", "0,"}, {"1024,", "-1,"},
		{"été", "a\xffb"}, {"été", `\u00e9t\u00e9`},
		{`"kind":"file"`, `"kind":"dir","kind":"file"`},
		{`"size":`, `"unknown":{"x":2},"SIZE":`},
		{"}]", "},]"}, {"}]", "}] []"}, {"}]", "}]\u00a0"}, {"}]", "},null]"},
	} {
		f.Add(bytes.Replace(data, []byte(change[0]), []byte(change[1]), 1))
	}
	for _, raw := range []string{"[]", "null", "{}", "[", "[{},", "[null]", "[{},{}] \r\n"} {
		f.Add([]byte(raw))
	}
	f.Fuzz(comparePageDecoder)
}

func TestRestoreIndexIdentifiers(t *testing.T) {
	id := strings.Repeat("a", 64)
	for i := range 256 {
		got := validID(id[:29] + string([]byte{byte(i)}) + id[30:])
		want := strings.IndexByte("0123456789abcdef", byte(i)) >= 0
		if got != want {
			t.Fatalf("invalid result %v for byte %x", got, i)
		}
	}
	for _, raw := range []string{"{}", `{"bad":1}`, fmt.Sprintf(`{"%s":1}`, id[:63]), fmt.Sprintf(`{"%s":0}`, id), fmt.Sprintf(`{"%s":%d}`, id, maxChunk+1)} {
		if _, err := decodeIndex([]byte(raw)); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	for _, raw := range []string{fmt.Sprintf(`{"%s":123}`, id), fmt.Sprintf(`{ "%s":23,"%s":24 }`, id, id)} {
		var want map[string]int64
		if err := json.Unmarshal([]byte(raw), &want); err != nil {
			t.Fatal(err)
		}
		got, err := decodeIndex([]byte(raw))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded index %v, %v", got, err)
		}
	}
}

func BenchmarkRestoreMetadata(b *testing.B) {
	index := make(map[string]int64)
	entries := make([]model.Entry, entriesPerPage)
	for i := range entries {
		group := fmt.Sprintf("group-%04d", i/512)
		e := restoreRecord()
		if i%512 == 0 {
			e = model.Entry{Path: group, Kind: "dir", Mode: 0755, Mtime: e.Mtime}
		} else {
			e.Path = fmt.Sprintf("%s/file-%08d.bin", group, i)
			e.Chunks[0] = fmt.Sprintf("%x", sha256.Sum256([]byte(e.Path)))
			e.PackRefs[0] = uint32(i / 1024)
			index[e.Chunks[0]] = e.Size
		}
		entries[i] = e
	}
	page, err := json.Marshal(entries)
	if err != nil {
		b.Fatal(err)
	}
	rawIndex, err := json.Marshal(index)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("page/standard", func(b *testing.B) {
		b.SetBytes(int64(len(page)))
		for b.Loop() {
			got := make([]model.Entry, 0, min(entriesPerPage, len(page)/160))
			err := json.Unmarshal(page, &got)
			if err != nil || len(got) != len(entries) {
				b.Fatal(err)
			}
		}
	})
	b.Run("page/current", func(b *testing.B) {
		b.SetBytes(int64(len(page)))
		for b.Loop() {
			got, err := decodePage(b.Context(), page)
			if err != nil || len(got) != len(entries) {
				b.Fatal(err)
			}
		}
	})
	b.Run("index/previous", func(b *testing.B) {
		b.SetBytes(int64(len(rawIndex)))
		for b.Loop() {
			var got map[string]int64
			if err := json.Unmarshal(rawIndex, &got); err != nil || len(got) != len(index) {
				b.Fatal(err)
			}
			var total int64
			for cid, n := range got {
				if len(cid) != 64 || strings.ToLower(cid) != cid || n <= 0 || n > maxChunk {
					b.Fatal(cid)
				}
				if _, err := hex.DecodeString(cid); err != nil {
					b.Fatal(err)
				}
				total += n
			}
			if total > maxPackRaw {
				b.Fatal(total)
			}
		}
	})
	b.Run("index/current", func(b *testing.B) {
		b.SetBytes(int64(len(rawIndex)))
		for b.Loop() {
			got, err := decodeIndex(rawIndex)
			if err != nil || len(got) != len(index) {
				b.Fatal(err)
			}
		}
	})
}

// Guard both the fast path and fallback with the original JSON semantics.
// In particular, a valid prefix must never survive a failed decode.
func compareRestoreIndex(t *testing.T, data []byte) {
	t.Helper()
	var want map[string]int64
	valid := json.Unmarshal(data, &want) == nil && len(want) > 0 && len(want) <= maxItems
	var total int64
	for id, n := range want {
		if !validID(id) || n <= 0 || n > maxChunk {
			valid = false
			break
		}
		total += n
	}
	valid = valid && total <= maxPackRaw
	got, err := decodeIndex(data)
	if (err == nil) != valid || valid && !reflect.DeepEqual(got, want) || err != nil && got != nil {
		t.Fatalf("index mismatch on %.180q, original valid=%v, got %d entries, %v", data, valid, len(got), err)
	}
}

func TestCanonicalIndex(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	encoded := fmt.Appendf(nil, "{\"%s\":1,\"%s\":%d}", a, b, maxChunk)
	if !decodeCanonicalIndex(encoded, make(map[string]int64)) {
		t.Fatal("writer format missed")
	}
	compareRestoreIndex(t, encoded)
	for n := 0; n < len(encoded); n++ {
		compareRestoreIndex(t, encoded[:n])
	}
	for _, raw := range []string{
		"{\"" + a + "\":1,\"" + a + "\":2}",
		"{\"" + b + "\":3,\"" + a + "\":2}",
		"{\"" + a + "\":2,\"" + b + "\":011}",
		"{\"" + a + "\":2,\"" + b + "\":1e2}",
		string(encoded) + " {}", string(encoded) + "\n",
		"{\"" + a + "\":1,\"" + b + "\":922337203685477580799}",
		"{\"" + a + "\":1,\"" + b + "\":null}",
	} {
		if decodeCanonicalIndex([]byte(raw), make(map[string]int64)) {
			t.Fatalf("unexpected fast path for %s", raw)
		}
		compareRestoreIndex(t, []byte(raw))
	}
	for _, tc := range []struct{ count, size int }{{maxItems, 1}, {maxItems + 1, 1}, {maxPackRaw / maxChunk, maxChunk}, {maxPackRaw/maxChunk + 1, maxChunk}} {
		m := make(map[string]int, tc.count)
		for j := range tc.count {
			m[fmt.Sprintf("%064x", j)] = tc.size
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		compareRestoreIndex(t, raw)
	}
}

func FuzzRestoreIndexDecoding(f *testing.F) {
	a, b := strings.Repeat("1", 64), strings.Repeat("f", 64)
	for _, s := range []string{"{}", "null", fmt.Sprintf("{\"%s\":1,\"%s\":101}", a, b), fmt.Sprintf("{\"%s\":7}", a), fmt.Sprintf("{\"%s\":3,\"%s\":4}", a, a)} {
		f.Add([]byte(s))
	}
	f.Fuzz(compareRestoreIndex)
}
