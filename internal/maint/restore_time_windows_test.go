package maint

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestWindowsSiblingTimes(t *testing.T) {
	r := setup(t)
	r.chunks(t, "payload")
	entries := []model.Entry{{Kind: "dir", Path: "data", Mode: 0700}}
	for i := range 96 {
		e := r.file(fmt.Sprintf("data/f%03d", i), "payload")
		e.Mtime = e.Mtime.Add(time.Duration(i) * 100 * time.Nanosecond)
		entries = append(entries, e)
	}
	id := r.snapshot(t, "local", "tree", 0, entries)
	dest := t.TempDir()
	if err := Restore(t.Context(), r.s, r.v, id, "", dest, 4); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries[1:] {
		p := filepath.Join(dest, e.Path)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(e.Mtime) {
			t.Fatalf("%s time %s, expected %s", e.Path, info.ModTime(), e.Mtime)
		}
		if data, err := os.ReadFile(p); err != nil || string(data) != "payload" {
			t.Fatalf("restore %s: %q, %v", e.Path, data, err)
		}
	}
}
