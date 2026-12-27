//go:build linux && (amd64 || arm64)

package maint

import (
	"context"
	"errors"
	"os"
	"path"
	"testing"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
)

// Interrupt a prepared directory partway through staging.
type stopAtLeafFile struct {
	context.Context
	cancel context.CancelFunc
	root   *os.Root
	file   string
}

func (c stopAtLeafFile) Err() error {
	if _, err := c.root.Lstat(c.file); err == nil {
		c.cancel()
	}
	return c.Context.Err()
}

func TestPreparedLeafPublication(t *testing.T) {
	for _, scenario := range []string{"success", "cancel", "collision", "missing-chunk", "split"} {
		t.Run(scenario, func(t *testing.T) {
			q := newFileSync(syncWindow)
			if q == nil {
				t.Skip("Linux native asynchronous sync unavailable")
			}
			defer func() { leafOK(t, q.close()) }()
			r, s, names, entries := leafFixture(t, 3*syncWindow+7)
			dir := "tree/bucket"
			tmp := path.Join("tree", r.leafName(s, dir))
			byName := map[string]*model.Entry{}
			d := &denseTree{folders: map[string]*denseFolder{}}
			for _, parent := range []string{"tree", dir} {
				if !d.add(&model.Entry{Kind: "dir", Path: parent}, byName) {
					t.Fatal(parent)
				}
			}
			for i, name := range names {
				e := entries[name]
				if i%2 == 0 {
					e.Mode = 0600
				} else {
					e.Mode = 0640
				}
				e.PackRefs = []uint32{0}
				if !d.add(e, byName) {
					t.Fatal(name)
				}
			}
			s.dense = d
			ctx := t.Context()
			switch scenario {
			case "cancel":
				run, cancel := context.WithCancel(ctx)
				defer cancel()
				ctx = stopAtLeafFile{run, cancel, s.root, path.Join(tmp, path.Base(names[93]))}
			case "collision":
				leafOK(t, s.root.Mkdir(dir, 0700))
				leafOK(t, s.root.WriteFile(dir+"/preserve", []byte("original"), 0600))
			case "missing-chunk":
				d.folders[dir].files[syncWindow+42].id = chunkID{}
			}
			p := startRestoreProgress(func(RestoreProgress) {}, len(names), int64(len(names)*7))
			data, err := new(leafScratch).prepare(ctx, r, d.folders[dir])
			if scenario == "missing-chunk" {
				if err == nil || data != nil {
					t.Fatal("unverified leaf escaped preparation")
				}
				return
			}
			leafOK(t, err)
			if len(data) != len(names) {
				t.Fatal("not prepared")
			}
			writer := leafWriter{queue: q, window: syncWindow, prepared: data, split: scenario == "split"}
			// A completed copy must not depend on the pack cache. Invalidate
			// the fixture's catalog after preparation to catch accidental reads.
			r.c = nil
			err = r.publishLeaf(ctx, s, dir, names, byName, p, writer)
			if scenario == "success" || scenario == "split" {
				leafOK(t, err)
				if p.counts.FilesDone != len(names) || p.counts.BytesDone != p.counts.BytesTotal {
					t.Fatal(p.counts)
				}
				for _, name := range names {
					b, err := s.root.ReadFile(name)
					leafOK(t, err)
					st, err := s.root.Stat(name)
					leafOK(t, err)
					if string(b) != "content" || !st.ModTime().Equal(entries[name].Mtime) || st.Mode().Perm() != os.FileMode(entries[name].Mode) {
						t.Fatal(name)
					}
				}
				return
			}
			if err == nil || p.counts.FilesDone != 0 {
				t.Fatal("invalid group published", err, p.counts)
			}
			if scenario == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if scenario == "collision" {
				b, e := s.root.ReadFile(dir + "/preserve")
				if !errors.Is(err, unix.EEXIST) || e != nil || string(b) != "original" {
					t.Fatal("existing directory replaced", err, e)
				}
			} else if _, e := s.root.Lstat(dir); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("visible failed directory", e)
			}
		})
	}
}

func TestPreparedLeafOwnsVerifiedBytes(t *testing.T) {
	r, _, names, entries := leafFixture(t, 3)
	key, ok := decodeChunk(entries[names[0]].Chunks[0])
	if !ok {
		t.Fatal("expected a chunk ID")
	}
	rec := denseFile{id: key, size: 7}
	folder := &denseFolder{files: []denseFile{rec, rec, rec}, bytes: 21}
	data, err := new(leafScratch).prepare(t.Context(), r, folder)
	leafOK(t, err)
	loc, ok := r.c.findKey(key)
	if !ok {
		t.Fatal("missing chunk")
	}
	chunks, err := r.readPack(t.Context(), loc.pack)
	leafOK(t, err)
	chunks[entries[names[0]].Chunks[0]][0] = '?'
	for _, b := range data {
		if string(b) != "content" || cap(b) != 7 {
			t.Fatal("prepared payload still aliases pack or neighbor")
		}
	}
	folder.bytes = 22
	if b, err := new(leafScratch).prepare(t.Context(), r, folder); err == nil || b != nil {
		t.Fatal("accepted oversized byte estimate")
	}
	folder.bytes = 20
	if b, err := new(leafScratch).prepare(t.Context(), r, folder); err == nil || b != nil {
		t.Fatal("accepted inconsistent folder size")
	}
	folder.bytes = 2<<20 + 1
	skipped, err := new(leafScratch).prepare(t.Context(), r, folder)
	if err != nil || skipped != nil {
		t.Fatal("unexpected allocation for wide directory", err)
	}
	folder.bytes = 21
	folder.files[2].id = chunkID{}
	if b, err := new(leafScratch).prepare(t.Context(), r, folder); err == nil || b != nil {
		t.Fatal("partial preparation escaped")
	}
}
