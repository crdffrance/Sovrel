package engine

import (
	"bytes"
	"encoding/json"
	"sovrel.local/sovrel/internal/model"
	"strings"
	"testing"
	"time"
)

func TestEncodeMixedPageMatchesLegacy(t *testing.T) {
	entries := make([]model.Entry, 512)
	for i := range entries {
		entries[i] = model.Entry{Kind: "file", Path: "data/a", Mode: 0644, UID: i, GID: -1, Size: 113, Mtime: time.Unix(int64(i), int64(i)).In(time.FixedZone("zone", 3600)), PackRefs: []uint32{uint32(i)}, Chunks: []string{strings.Repeat("a", 64)}}
		if i < 256 {
			entries[i].Path += string(byte(i))
		}
	}
	entries[256].Target = "escaped\""
	entries[257].Kind = "dir"
	entries[258].Attributes = map[string][]byte{"attr": {7, 8, 9}}
	entries[259].Mtime = time.Time{}
	entries[260].Chunks = []string{"broken\""}
	entries[261].PackRefs = nil
	entries[262].Path = "données/漢字\u2028"
	got, err := encodePage(entries)
	want, e := json.Marshal(entries)
	if err != nil || e != nil || !bytes.Equal(got, want) {
		t.Fatalf("manifest encoding differs (%v, %v)", err, e)
	}
	entries[400].Mtime = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := encodePage(entries); err == nil {
		t.Fatal("invalid timestamp accepted")
	}
}
