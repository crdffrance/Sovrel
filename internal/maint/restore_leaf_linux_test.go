//go:build linux && (amd64 || arm64)

package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
)

func leafOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func leafFixture(t *testing.T, n int) (*blockReader, *restoreState, []string, map[string]*model.Entry) {
	t.Helper()
	repo := setup(t)
	repo.chunks(t, "content")
	c, err := readCatalog(t.Context(), repo.s, repo.v, 2)
	leafOK(t, err)
	root, err := os.OpenRoot(t.TempDir())
	leafOK(t, err)
	t.Cleanup(func() { root.Close() })
	leafOK(t, root.Mkdir("tree", 0700))
	r := newBlockReader(repo.s, repo.v, c, 2)
	s := &restoreState{root: root, tag: "test"}
	var names []string
	entries := map[string]*model.Entry{}
	for i := range n {
		e := repo.file(fmt.Sprintf("tree/bucket/f%05d", i), "content")
		entries[e.Path] = &e
		names = append(names, e.Path)
	}
	return r, s, names, entries
}

func TestLeafPublication(t *testing.T) {
	for _, dense := range []bool{false, true} {
		t.Run(fmt.Sprintf("dense=%t", dense), func(t *testing.T) { checkLeafPublication(t, dense) })
	}
}

func checkLeafPublication(t *testing.T, dense bool) {
	for _, test := range []string{"success", "cancel", "sync", "space", "close", "collision", "extra", "swap", "rewrite", "parent", "staging"} {
		t.Run(test, func(t *testing.T) {
			r, s, names, entries := leafFixture(t, syncWindow+2)
			// Exercise both private and non-default permissions in each window.
			for i, name := range names {
				if i%2 == 0 {
					entries[name].Mode = 0600
				}
			}
			root := s.root
			dir := "tree/bucket"
			tmp := path.Join("tree", r.leafName(s, dir))
			first := path.Join(tmp, path.Base(names[0]))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			progress := startRestoreProgress(func(RestoreProgress) {}, len(names), int64(len(names)*7))
			calls := 0
			syncer := testFileSync(func(batch []pendingFile) (int, error) {
				if _, err := root.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("early publication: %v", err)
				}
				calls++
				if calls == 1 {
					return 1, batch[0].out.Sync()
				}
				switch test {
				case "cancel":
					cancel()
				case "sync":
					return 0, unix.EIO
				case "space":
					return 0, unix.ENOSPC
				case "close":
					leafOK(t, batch[0].out.Close())
					return len(batch), nil
				case "collision":
					leafOK(t, root.Mkdir(dir, 0700))
					leafOK(t, root.WriteFile(dir+"/other", []byte("keep"), 0600))
				case "extra":
					leafOK(t, root.WriteFile(tmp+"/extra", nil, 0600))
				case "swap":
					leafOK(t, root.Rename(first, tmp+"/outside"))
					leafOK(t, root.Rename(tmp+"/outside", "tree/outside"))
					leafOK(t, root.Symlink("../outside", first))
				case "rewrite":
					time.Sleep(2 * time.Millisecond)
					leafOK(t, root.WriteFile(first, []byte("changed"), 0600))
				case "parent":
					leafOK(t, root.Rename("tree", "moved"))
					leafOK(t, root.Mkdir("tree", 0700))
				case "staging":
					leafOK(t, root.Rename(tmp, "moved"))
					leafOK(t, root.Mkdir(tmp, 0700))
				}
				return 0, nil
			})
			publishEntries := entries
			if dense {
				d := &denseTree{folders: map[string]*denseFolder{}}
				publishEntries = map[string]*model.Entry{}
				for _, parent := range []string{"tree", dir} {
					if !d.add(&model.Entry{Kind: "dir", Path: parent}, publishEntries) {
						t.Fatal(parent)
					}
				}
				for _, name := range names {
					e := entries[name]
					e.PackRefs = []uint32{0}
					if !d.add(e, publishEntries) {
						t.Fatal(name)
					}
				}
				s.dense = d
			}
			err := r.publishLeaf(ctx, s, dir, names, publishEntries, progress, leafWriter{queue: syncer, window: syncWindow, split: dense})
			if calls != 2 {
				t.Fatalf("got %d syncs: %v", calls, err)
			}
			if test == "success" {
				leafOK(t, err)
				if progress.counts.FilesDone != len(names) || progress.counts.BytesDone != progress.counts.BytesTotal {
					t.Fatal(progress.counts)
				}
				if _, err := root.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("stage retained")
				}
				for _, name := range names {
					b, err := root.ReadFile(name)
					leafOK(t, err)
					info, err := root.Stat(name)
					leafOK(t, err)
					if string(b) != "content" || !info.ModTime().Equal(entries[name].Mtime) || info.Mode().Perm() != os.FileMode(entries[name].Mode) {
						t.Fatal(name)
					}
				}
				return
			}
			if err == nil || progress.counts.FilesDone != 0 || progress.counts.BytesDone != 0 {
				t.Fatalf("unexpected publication: %v %+v", err, progress.counts)
			}
			if _, err := root.Lstat(names[0]); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published despite error")
			}
			if test == "collision" {
				b, err := root.ReadFile(dir + "/other")
				if err != nil || string(b) != "keep" {
					t.Fatal("collision overwrote a file")
				}
			}
		})
	}
}

func TestLeafMetadataOnOpenedInode(t *testing.T) {
	for _, tc := range []struct {
		name            string
		created, wanted os.FileMode
		otherGroup      bool
	}{
		{"private", 0600, 0600, false},
		{"restrictive-mask", 0400, 0600, false},
		{"inherited-group", 0600, 0600, true},
		{"read-only", 0600, 0400, false},
		{"shared", 0600, 0644, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, err := os.Open(t.TempDir())
			leafOK(t, err)
			defer parent.Close()
			f, err := os.CreateTemp(parent.Name(), "item")
			leafOK(t, err)
			defer f.Close()
			leafOK(t, f.Chmod(tc.created))
			if tc.otherGroup {
				if os.Geteuid() != 0 {
					t.Skip("requires root to simulate a different inherited group")
				}
				leafOK(t, f.Chown(-1, os.Getegid()+1))
			}
			want := model.Entry{Mode: uint32(tc.wanted), UID: os.Geteuid(), GID: os.Getegid(), Mtime: time.Unix(1600000000, 123456000)}
			var recorded, actual unix.Stat_t
			leafOK(t, stageLeafMetadata(t.Context(), parent, path.Base(f.Name()), f, &want, &recorded))
			leafOK(t, unix.Fstat(int(f.Fd()), &actual))
			if leafID(&actual) != leafID(&recorded) || actual.Mode&07777 != want.Mode ||
				int(actual.Uid) != want.UID || int(actual.Gid) != want.GID ||
				actual.Mtim.Nano() != want.Mtime.UnixNano() {
				t.Fatalf("wrong staged metadata or stale file identity: %+v", recorded)
			}
		})
	}
}

// Isolate metadata syscalls from the variability of file creation and
// fsync. Both paths use the same open inode, final identity check and mode.
func BenchmarkLeafMetadata(b *testing.B) {
	parent, err := os.Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer parent.Close()
	f, err := os.CreateTemp(parent.Name(), "metadata")
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	name := path.Base(f.Name())
	entry := model.Entry{Mode: 0600, UID: os.Geteuid(), GID: os.Getegid(), Mtime: time.Unix(1600000000, 123456000)}
	for _, variant := range []string{"original", "checked"} {
		b.Run(variant, func(b *testing.B) {
			ctx := b.Context()
			var st unix.Stat_t
			b.ReportAllocs()
			for b.Loop() {
				if variant == "original" {
					err = fileMetadata(ctx, parent, name, f, entry)
					if err == nil {
						err = unix.Fstat(int(f.Fd()), &st)
					}
				} else {
					err = stageLeafMetadata(ctx, parent, name, f, &entry, &st)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
			if st.Mode&07777 != entry.Mode || st.Mtim.Nano() != entry.Mtime.UnixNano() {
				b.Fatal("metadata mismatch")
			}
		})
	}
}

func TestLeafReuseAfterPartialWindow(t *testing.T) {
	r, s, names, entries := leafFixture(t, minSyncGroup+2)
	dir := "tree/bucket"
	tmp := path.Join("tree", r.leafName(s, dir))
	conflict := path.Join(tmp, path.Base(names[len(names)-1]))
	var window []pendingFile
	q := testFileSync(func(batch []pendingFile) (int, error) {
		window = batch
		leafOK(t, s.root.WriteFile(conflict, []byte("keep"), 0600))
		return 0, nil
	})
	err := r.publishLeaf(t.Context(), s, dir, names, entries, &restoreProgress{}, leafWriter{queue: q, window: minSyncGroup})
	if !errors.Is(err, os.ErrExist) || errors.Is(err, os.ErrClosed) || len(window) != minSyncGroup {
		t.Fatalf("unexpected second-window failure: %v", err)
	}
	for _, slot := range window {
		if slot.out != nil {
			t.Fatal("retained a file in the descriptor window")
		}
	}
	got, err := s.root.ReadFile(conflict)
	if err != nil || string(got) != "keep" {
		t.Fatalf("overwrote a collision: %v", err)
	}
	if _, err := s.root.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published an incomplete directory: %v", err)
	}
}

func TestLeafWorkerLayout(t *testing.T) {
	for _, tt := range []struct {
		tree   *denseTree
		btrfs  bool
		dirs   int
		paired bool
	}{
		{nil, true, 4, false},
		{&denseTree{}, true, 4, false},
		{&denseTree{count: 65536, bytes: 65536 * 512}, true, 2, true},
		{&denseTree{count: 65536, bytes: 65536*512 + 1}, true, 4, false},
		{&denseTree{count: 65536, bytes: 65536 * 2048}, true, 4, false},
		{&denseTree{count: 65536, bytes: 65536 * 32}, false, 4, false},
		{&denseTree{count: 65536, bytes: 65536 * 2048}, false, 4, false},
	} {
		n, paired := largeLeafWriters(tt.tree, tt.btrfs)
		if n != tt.dirs || paired != tt.paired {
			t.Errorf("layout for %+v, btrfs=%t: got (%d,%t), want (%d,%t)", tt.tree, tt.btrfs, n, paired, tt.dirs, tt.paired)
		}
	}
}

// A collision in either half must stop publication before the first sync.
// The other half can already own descriptors past the failed position.
func TestLeafSplitWindows(t *testing.T) {
	const count = syncWindow - 1 // uneven halves
	for _, clash := range []int{0, count/2 - 1, count / 2, count - 1, -1} {
		t.Run(fmt.Sprintf("collision=%d", clash), func(t *testing.T) {
			r, s, names, entries := leafFixture(t, count)
			r.workers = 4
			base, err := s.root.Open("tree")
			leafOK(t, err)
			defer base.Close()
			if clash >= 0 {
				leafOK(t, s.root.WriteFile("tree/"+path.Base(names[clash]), []byte("existing"), 0600))
			}
			var records []denseFile
			for i, name := range names {
				e := entries[name]
				id, ok := decodeChunk(e.Chunks[0])
				if !ok {
					t.Fatal(name)
				}
				records = append(records, denseFile{id: id, mode: uint32(0600 | i%2*040), uid: uint32(e.UID), gid: uint32(e.GID), sec: e.Mtime.Unix() + int64(i), size: uint32(e.Size)})
			}
			syncs := 0
			q := testFileSync(func(batch []pendingFile) (int, error) {
				syncs++
				for i, p := range batch {
					if p.out == nil || p.name != path.Base(names[i]) {
						t.Fatalf("missing or misplaced descriptor at %d", i)
					}
				}
				return 0, nil // require an individual sync on every descriptor
			})
			group := make([]pendingFile, count)
			ids := make([]leafIdentity, count)
			err = r.writeLeafBatch(t.Context(), base, names, nil, leafWriter{queue: q, window: syncWindow, split: true}, ids, group, base.Sync, records)
			for i, p := range group {
				if p.out != nil || p.name != "" {
					t.Fatalf("retained slot %d", i)
				}
			}
			if clash >= 0 {
				if !errors.Is(err, os.ErrExist) || syncs != 0 {
					t.Fatalf("error %v, syncs %d", err, syncs)
				}
				data, err := s.root.ReadFile("tree/" + path.Base(names[clash]))
				leafOK(t, err)
				if string(data) != "existing" {
					t.Fatal("overwrote the existing file")
				}
				return
			}
			leafOK(t, err)
			if syncs != 1 {
				t.Fatalf("want one sync submission, got %d", syncs)
			}
			for i, name := range names {
				var st unix.Stat_t
				leafOK(t, unix.Fstatat(int(base.Fd()), path.Base(name), &st, unix.AT_SYMLINK_NOFOLLOW))
				if leafID(&st) != ids[i] || st.Mtim.Sec != records[i].sec || st.Mode&0777 != records[i].mode {
					t.Fatalf("incorrect file metadata at %d", i)
				}
			}
		})
	}
}

func TestLeafRecovery(t *testing.T) {
	for _, test := range []string{"resume", "again", "changed", "prefix", "link", "fifo", "extra", "collision", "foreign", "public", "cancel"} {
		t.Run(test, func(t *testing.T) {
			r, s, names, entries := leafFixture(t, 2)
			s.resuming = true
			root := s.root
			dir := "tree/bucket"
			tmp := path.Join("tree", r.leafName(s, dir))
			leafOK(t, root.Mkdir(dir, 0700))
			leafOK(t, root.Mkdir(tmp, 0700))
			parent, err := anchor(root, "tree", false)
			leafOK(t, err)
			defer parent.Close()
			first, last := tmp+"/f00000", tmp+"/f00001"
			slot := s.partialNames(r.v, names[0])[0]
			leafOK(t, root.WriteFile(first, []byte("content"), 0600))
			leafOK(t, root.WriteFile(last, []byte("con"), 0600))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch test {
			case "again":
				leafOK(t, root.Rename(first, slot))
			case "changed":
				leafOK(t, root.WriteFile(last, []byte("corrupt"), 0600))
			case "prefix":
				leafOK(t, root.WriteFile(last, []byte("xyz"), 0600))
			case "link":
				leafOK(t, root.Link(last, "tree/link"))
			case "fifo":
				leafOK(t, root.Remove(last))
				leafOK(t, unix.Mkfifoat(int(parent.Fd()), path.Base(tmp)+"/f00001", 0600))
			case "extra":
				leafOK(t, root.WriteFile(tmp+"/other", nil, 0600))
			case "collision":
				leafOK(t, root.WriteFile(slot, []byte("keep"), 0600))
			case "foreign":
				s.tag = "other"
			case "public":
				leafOK(t, root.Chmod(tmp, 0755))
			case "cancel":
				cancel()
			}
			err = r.recoverLeaf(ctx, parent, s, dir, names, entries)
			switch test {
			case "resume", "again":
				leafOK(t, err)
				if _, err := root.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("staging directory not removed")
				}
				for _, name := range names {
					leafOK(t, r.restoreOne(ctx, root, restoreFile{name, entries[name]}, &restoreProgress{}, s))
					b, err := root.ReadFile(name)
					if err != nil || string(b) != "content" {
						t.Fatalf("bad recovery %q: %v", b, err)
					}
				}
			case "foreign":
				leafOK(t, err)
			case "collision":
				b, e := root.ReadFile(slot)
				if err == nil || e != nil || string(b) != "keep" {
					t.Fatal("overwrote prior slot")
				}
			default:
				if err == nil {
					t.Fatal("accepted invalid staging directory")
				}
			}
			if test != "resume" && test != "again" {
				if _, err := root.Lstat(first); err != nil {
					t.Fatalf("moved file unexpectedly: %v", err)
				}
			}
		})
	}
}

func TestLeafPlanning(t *testing.T) {
	for _, width := range []int{syncWindow, 8192} {
		t.Run(fmt.Sprint(width), func(t *testing.T) { checkLeafPlanning(t, width) })
	}
}
func checkLeafPlanning(t *testing.T, width int) {
	r, s, names, entries := leafFixture(t, width)
	for _, name := range names {
		e := *entries[name]
		e.Path = "tree/extra/" + path.Base(name)
		entries[e.Path] = &e
		names = append(names, e.Path)
	}
	for _, name := range []string{"tree", "tree/bucket", "tree/extra"} {
		names = append(names, name)
		entries[name] = &model.Entry{Kind: "dir", Path: name}
	}
	slices.Sort(names)
	marker, err := s.root.Create(restoreMarker)
	leafOK(t, err)
	defer marker.Close()
	s.marker = marker
	if !supportsSyncGroups(s) {
		t.Skip("requires disk-backed restore")
	}
	check := func(want int, outputs map[string]string) {
		t.Helper()
		plan, count, err := r.planLeaves(t.Context(), s, names, outputs, entries)
		leafOK(t, err)
		if len(plan) != want || count != want*width {
			t.Fatalf("planned %d directories and %d files", len(plan), count)
		}
	}
	var fs unix.Statfs_t
	leafOK(t, unix.Fstatfs(int(marker.Fd()), &fs))
	switch fs.Type {
	case unix.BTRFS_SUPER_MAGIC, unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.OVERLAYFS_SUPER_MAGIC:
	default:
		check(0, nil)
		return
	}
	check(2, nil)
	check(0, map[string]string{})
	s.resuming = true
	check(0, nil) // No authenticated preflight state.
	s.existing = map[string]bool{"tree": true}
	check(2, nil)
	s.existing["tree/bucket"] = true
	check(0, nil)
	delete(s.existing, "tree/bucket")
	s.existing["tree/extra/f00000"] = true
	check(0, nil)
	delete(s.existing, "tree/extra/f00000")
	tmp := path.Join("tree", r.leafName(s, "tree/bucket"))
	leafOK(t, s.root.Mkdir(tmp, 0700))
	check(0, nil)
	leafOK(t, s.root.Remove(tmp))
	leafOK(t, s.root.Symlink("missing", tmp))
	check(0, nil)
	leafOK(t, s.root.Remove(tmp))
	check(2, nil)
	s.resuming = false
	r.workers = 1
	check(0, nil)
	r.workers = 2
	name := "tree/bucket/f00001"
	s.linkTargets = map[string]bool{name: true}
	check(0, nil)
	s.linkTargets = nil
	e := entries[name]
	e.Kind = "symlink"
	check(0, nil)
	e.Kind = "file"
	e.Mode = 0
	check(0, nil)
	e.Mode = 0600
	e.Size = maxSyncFile + 1
	check(0, nil)
	e.Size = 7
	// Base pack, adjacent pack and incremental edits must stay together.
	for i := 1; i <= restorePackSlots; i++ {
		key := fmt.Sprintf("pack%d", i)
		r.c.chunks[key] = location{pack: key, size: 7}
		entries[fmt.Sprintf("tree/bucket/f%05d", i)].Chunks = []string{key}
		if i < packCapacity(parallel.MemoryBudget(), r.workers) {
			check(2, nil)
		} else {
			check(0, nil)
		}
	}
	entries["tree/bucket/f00004"].Chunks = []string{"pack1"}
	check(2, nil)
	names = append(names, "tree/z")
	entries["tree/z"] = &model.Entry{Kind: "file", Size: 7, Chunks: []string{"pack1"}}
	check(2, nil)
	if len(r.collect) != 1 || len(r.collect["pack1"]) != 1 {
		t.Fatal("loose file was not planned")
	}
	entries["tree/z"].Chunks = []string{"pack1", "pack2"}
	entries["tree/z"].Size = 14
	check(2, nil)
	if r.collect != nil {
		t.Fatal("multi-chunk file entered the shared cache")
	}
	entries["tree/z"].Size = 7
	// An unrelated large file does not require the folder packs.
	r.c.chunks["other"] = location{pack: "other", size: 7}
	entries["tree/z"].Chunks = []string{"other"}
	check(2, nil)
}

// Mix a verified file, an interrupted directory, and two untouched
// directories in a single selection. A corrupt stage must stop the restore
// before publication of either new directory.
func TestLeafMixedResume(t *testing.T) {
	repo := setup(t)
	repo.chunks(t, "content")
	entries := []model.Entry{{Kind: "dir", Path: "tree", Mode: 0700}}
	for _, dir := range []string{"tree/a", "tree/b", "tree/c", "tree/d"} {
		entries = append(entries, model.Entry{Kind: "dir", Path: dir, Mode: 0700})
		for i := range syncWindow {
			entries = append(entries, repo.file(fmt.Sprintf("%s/%04d", dir, i), "content"))
		}
	}
	id := repo.snapshot(t, "pc", "docs", 0, entries)
	for _, test := range []string{"valid", "interrupted-again", "changed-stage", "changed-published", "changed-slot"} {
		t.Run(test, func(t *testing.T) {
			dest := t.TempDir()
			root, err := os.OpenRoot(dest)
			leafOK(t, err)
			defer root.Close()
			tag, err := markerTag(dest, repo.v, id, "")
			leafOK(t, err)
			s := &restoreState{tag: tag}
			stage := path.Join("tree", (&blockReader{v: repo.v}).leafName(s, "tree/b"))
			leafOK(t, root.WriteFile(restoreMarker, []byte(tag), 0600))
			for _, name := range []string{"tree", "tree/a", stage} {
				leafOK(t, root.Mkdir(name, 0700))
			}
			write := func(name, content, bad string) {
				if test == bad {
					content = "changed"
				}
				leafOK(t, root.WriteFile(name, []byte(content), 0600))
			}
			write("tree/a/0000", "content", "changed-published")
			existing, err := root.Stat("tree/a/0000")
			leafOK(t, err)
			write(s.partialNames(repo.v, "tree/a/0001")[1], "con", "changed-slot")
			write(stage+"/0000", "con", "changed-stage")
			remaining := 4*syncWindow - 1
			if test == "interrupted-again" {
				run, stop := context.WithCancel(t.Context())
				defer stop()
				err = RestoreWithProgress(run, repo.s, repo.v, id, "", dest, "", func(p RestoreProgress) {
					if p.BytesDone > 0 {
						stop()
					}
				}, 2)
				if !errors.Is(err, context.Canceled) || !HasRestoreMarker(dest) {
					t.Fatalf("lost resumability on a second stop: %v", err)
				}
				// Sibling writers may have published another complete group.
				remaining = 0
				for _, e := range entries {
					if e.Kind == "file" {
						if _, err := root.Lstat(e.Path); errors.Is(err, os.ErrNotExist) {
							remaining++
						} else {
							leafOK(t, err)
						}
					}
				}
			}
			var last RestoreProgress
			err = RestoreWithProgress(t.Context(), repo.s, repo.v, id, "", dest, "", func(p RestoreProgress) { last = p }, 4)
			if strings.HasPrefix(test, "changed-") {
				if err == nil || !HasRestoreMarker(dest) {
					t.Fatalf("changed data was accepted: %v", err)
				}
				if test != "changed-slot" {
					if _, err := root.Lstat("tree/c/0000"); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("published before checking prior data: %v", err)
					}
				}
				return
			}
			leafOK(t, err)
			if HasRestoreMarker(dest) || last.FilesDone != remaining || last.FilesTotal != last.FilesDone ||
				last.BytesTotal != int64(last.FilesTotal*7) || last.BytesDone != last.BytesTotal {
				t.Fatalf("resume progress: %+v", last)
			}
			now, err := root.Stat("tree/a/0000")
			leafOK(t, err)
			if !os.SameFile(existing, now) {
				t.Fatal("a completed file was replaced")
			}
			if _, err := root.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging directory retained: %v", err)
			}
			for _, e := range entries {
				if e.Kind == "file" {
					got, err := root.ReadFile(e.Path)
					if err != nil || string(got) != "content" {
						t.Fatalf("invalid restored content at %s: %v", e.Path, err)
					}
				}
			}
		})
	}
}

func TestLeafRestoreAndResume(t *testing.T) {
	repo := setup(t)
	dirs := []string{"tree", "tree/a", "tree/b", "tree/c"}
	var entries []model.Entry
	repo.chunks(t, "content")
	for _, dir := range dirs {
		entries = append(entries, model.Entry{Kind: "dir", Path: dir, Mode: 0700, UID: os.Getuid(), GID: os.Getgid()})
		if dir == "tree" {
			continue
		}
		for i := range syncWindow {
			entry := repo.file(fmt.Sprintf("%s/%04d", dir, i), "content")
			if i%7 == 0 {
				entry.Mode = 0400
			}
			entries = append(entries, entry)
		}
	}
	id := repo.snapshot(t, "pc", "docs", 0, entries)
	for _, interrupted := range []bool{false, true} {
		d := t.TempDir()
		if interrupted {
			ctx, cancel := context.WithCancel(t.Context())
			err := RestoreWithProgress(ctx, repo.s, repo.v, id, "", d, "", func(p RestoreProgress) {
				if p.BytesDone > 0 {
					cancel()
				}
			}, 2)
			cancel()
			if !errors.Is(err, context.Canceled) || !HasRestoreMarker(d) {
				t.Fatalf("expected resumable cancellation: %v", err)
			}
		}
		var last RestoreProgress
		leafOK(t, RestoreWithProgress(t.Context(), repo.s, repo.v, id, "", d, "", func(p RestoreProgress) { last = p }, 2))
		if HasRestoreMarker(d) || last.FilesDone != last.FilesTotal || last.BytesDone != last.BytesTotal || (!interrupted && last.FilesDone != 3*syncWindow) {
			t.Fatal(last)
		}
		for _, dir := range dirs {
			children, err := os.ReadDir(path.Join(d, dir))
			leafOK(t, err)
			if (dir == "tree" && len(children) != 3) || (dir != "tree" && len(children) != syncWindow) {
				t.Fatalf("unexpected children in %s: %d", dir, len(children))
			}
		}
		for _, e := range entries {
			if e.Kind != "file" {
				continue
			}
			f := path.Join(d, e.Path)
			b, err := os.ReadFile(f)
			leafOK(t, err)
			st, err := os.Stat(f)
			leafOK(t, err)
			if string(b) != "content" || st.Mode().Perm() != os.FileMode(e.Mode) || !st.ModTime().Equal(e.Mtime) {
				t.Fatal(e.Path)
			}
		}
	}
}

// A selection spanning many unrelated increments should use pack ordering
// when a directory-based traversal would evict and revisit the first pack.
func TestLeafFragmentedPacks(t *testing.T) {
	r, s, _, _ := leafFixture(t, 0)
	marker, err := s.root.Create(restoreMarker)
	leafOK(t, err)
	defer marker.Close()
	s.marker = marker
	entries := map[string]*model.Entry{"tree": {Kind: "dir"}}
	names := []string{"tree"}
	const packs = 2*restorePackSlots + 1
	for i := range packs + 1 {
		dir := fmt.Sprintf("tree/d%d", i)
		names = append(names, dir)
		entries[dir] = &model.Entry{Kind: "dir", Path: dir}
		key := fmt.Sprintf("p%d", i%packs)
		r.c.chunks[key] = location{pack: key, size: 7}
		for j := range minLeafFiles {
			name := fmt.Sprintf("%s/f%04d", dir, j)
			names = append(names, name)
			entries[name] = &model.Entry{Kind: "file", Size: 7, Mode: 0600, Chunks: []string{key}}
		}
	}
	control, _, err := r.planLeaves(t.Context(), s, names[:1+4*(minLeafFiles+1)], nil, entries)
	leafOK(t, err)
	if control == nil {
		t.Skip("requires supported disk-backed destination")
	}
	plan, n, err := r.planLeaves(t.Context(), s, names, nil, entries)
	leafOK(t, err)
	if len(plan) != packs || n != packs*minLeafFiles || plan["tree/d9"] != nil || len(r.collect["p0"]) != 1 {
		t.Fatalf("expected only the fragmented directory to fall back, got %d directories, %d files", len(plan), n)
	}
}

func TestLeafSharesVerifiedIncrementalPacks(t *testing.T) {
	repo := setup(t)
	values := []string{"first pack", "second pack", "incremental change", "next edit pack"}
	for _, v := range values {
		repo.chunks(t, v)
	}
	var entries []model.Entry
	for _, dir := range []string{"tree", "tree/a", "tree/b", "tree/c"} {
		entries = append(entries, model.Entry{Kind: "dir", Path: dir, Mode: 0700, UID: os.Getuid(), GID: os.Getgid()})
		if dir == "tree" {
			continue
		}
		for i := range syncWindow {
			entries = append(entries, repo.file(fmt.Sprintf("%s/%04d", dir, i), values[i%len(values)]))
		}
	}
	id := repo.snapshot(t, "pc", "docs", 0, entries)
	remote := &metadataReads{Store: repo.s, gets: make(map[string]int), lists: make(map[string]int)}
	d := t.TempDir()
	leafOK(t, RestoreWithProgress(t.Context(), remote, repo.v, id, "", d, "", nil, 2))
	packs := 0
	for key, n := range remote.gets {
		if strings.HasPrefix(key, "packs/") {
			if n != 1 {
				t.Fatalf("downloaded %q %d times", key, n)
			}
			packs++
		}
	}
	if packs != len(values) {
		t.Fatalf("expected four verified packs, got %d", packs)
	}
	for _, dir := range []string{"a", "b", "c"} {
		for i := range syncWindow {
			b, err := os.ReadFile(path.Join(d, "tree", dir, fmt.Sprintf("%04d", i)))
			leafOK(t, err)
			if string(b) != values[i%len(values)] {
				t.Fatalf("wrong content at %s/%d", dir, i)
			}
		}
	}
}

func TestLeafSyncRequiresBothResults(t *testing.T) {
	for _, name := range []string{"success", "directory", "files", "both", "cancel", "short"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dirStarted := make(chan struct{})
			filesStarted := make(chan struct{})
			dirDone := make(chan struct{})
			syncDir := func() error {
				close(dirStarted)
				defer close(dirDone)
				select {
				case <-filesStarted:
				case <-ctx.Done():
					return ctx.Err()
				}
				switch name {
				case "directory", "both":
					return unix.ENOSPC
				case "cancel":
					cancel()
				}
				return nil
			}
			q := testFileSync(func(batch []pendingFile) (int, error) {
				close(filesStarted)
				select {
				case <-dirStarted:
				case <-ctx.Done():
					return 0, ctx.Err()
				}
				switch name {
				case "files", "both":
					return 0, unix.EIO
				case "short":
					return 0, nil
				}
				return len(batch), nil
			})
			f, err := os.CreateTemp(t.TempDir(), "file-*")
			leafOK(t, err)
			defer f.Close()
			if name == "short" {
				leafOK(t, f.Close())
			}
			err = syncLeafBatch(ctx, []pendingFile{{name: "part", out: f}}, q, syncDir)
			select {
			case <-dirDone:
			default:
				t.Fatal("directory sync still running")
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("syncs failed to overlap")
			}
			if errors.Is(err, unix.EIO) != (name == "files" || name == "both") ||
				errors.Is(err, unix.ENOSPC) != (name == "directory" || name == "both") ||
				errors.Is(err, context.Canceled) != (name == "cancel") ||
				errors.Is(err, os.ErrClosed) != (name == "short") ||
				(err == nil) != (name == "success") {
				t.Fatalf("sync failure not propagated: %v", err)
			}
		})
	}
}

type delayedLeafRead struct{ store.Store }

func (s delayedLeafRead) Get(ctx context.Context, key string) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(75 * time.Millisecond):
		return s.Store.Get(ctx, key)
	}
}

// Both writers need the first pack. The second pack belongs to the third
// folder. The gate opens only if a spare download slot is put to use.
func TestLeafReadAheadSharedPack(t *testing.T) {
	repo := setup(t)
	prior := repo.chunks(t, "warmup")
	repo.chunks(t, "alpha")
	repo.chunks(t, "beta")
	cat, err := readCatalog(t.Context(), repo.s, repo.v, 2)
	leafOK(t, err)
	dirs := []string{"tree/a", "tree/b", "tree/c"}
	entries := map[string]*model.Entry{"tree": {Kind: "dir"}}
	names := []string{"tree"}
	for i, dir := range dirs {
		entries[dir] = &model.Entry{Kind: "dir", Path: dir}
		names = append(names, dir)
		value := "alpha"
		if i == 2 {
			value = "beta"
		}
		for j := range syncWindow {
			e := repo.file(fmt.Sprintf("%s/f%04d", dir, j), value)
			names = append(names, e.Path)
			entries[e.Path] = &e
		}
	}
	for _, damaged := range []bool{false, true} {
		root, err := os.OpenRoot(t.TempDir())
		leafOK(t, err)
		defer root.Close()
		leafOK(t, root.Mkdir("tree", 0700))
		marker, err := root.Create(restoreMarker)
		leafOK(t, err)
		defer marker.Close()
		state := &restoreState{root: root, marker: marker, tag: "test"}
		remote := &concurrentPackReads{Store: repo.s, second: make(chan struct{})}
		r := newBlockReader(remote, repo.v, cat, 2)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		plan, count, err := r.planLeaves(ctx, state, names, nil, entries)
		leafOK(t, err)
		if plan == nil {
			t.Skip("requires a supported disk-backed restore destination")
		}
		key := cat.chunks[entries["tree/c/f0000"].Chunks[0]].pack
		if count != 3*syncWindow || plan["tree/a"].ahead != key || plan["tree/b"].ahead != "" || plan["tree/c"].ahead != "" {
			t.Fatal("unexpected lookahead")
		}
		if damaged {
			leafOK(t, repo.s.Delete(ctx, "packs/"+key))
		}
		// Exercise the real latency threshold. Only the two selected
		// packs go through the two-reader gate.
		r.s = delayedLeafRead{repo.s}
		_, err = r.readPack(ctx, prior)
		leafOK(t, err)
		if !r.slowPack.Load() {
			t.Fatal("slow read went unnoticed")
		}
		r.s = remote
		err = r.publishLeaves(ctx, state, dirs, plan, entries, &restoreProgress{})
		if ctx.Err() != nil || remote.max.Load() != 2 || remote.arrivals.Load() != 2 || remote.active.Load() != 0 {
			t.Fatalf("unbounded, serial or unfinished fetch: %v max=%d reads=%d active=%d", err, remote.max.Load(), remote.arrivals.Load(), remote.active.Load())
		}
		if damaged {
			if r.groupFailures != nil {
				t.Fatal("a failed read survived the restore group")
			}
			if err == nil {
				t.Fatal("failed speculative read reported success")
			}
			if _, err := root.Lstat("tree/c"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published incomplete folder")
			}
			continue
		}
		leafOK(t, err)
		b, err := root.ReadFile("tree/c/f0000")
		leafOK(t, err)
		if string(b) != "beta" {
			t.Fatal("wrong pack")
		}
	}
}

// A subsequent writer can reach the same pack after Get returns but before
// the first writer finishes reporting the integrity failure.
func TestLeafFailedReadLifetime(t *testing.T) {
	repo := setup(t)
	key := repo.chunks(t, "sample")
	ctx := t.Context()
	cat, err := readCatalog(ctx, repo.s, repo.v, 2)
	leafOK(t, err)
	remote := &concurrentPackReads{Store: repo.s, second: make(chan struct{})}
	remote.once.Do(func() { close(remote.second) })
	r := newBlockReader(remote, repo.v, cat, 2)
	data, err := repo.s.Get(ctx, "packs/"+key)
	leafOK(t, err)
	leafOK(t, repo.s.Delete(ctx, "packs/"+key))
	r.groupFailures = make(map[string]error)
	for range 2 {
		if _, err := r.readPack(ctx, key); err == nil {
			t.Fatal("missing pack was accepted")
		}
	}
	if remote.arrivals.Load() != 1 {
		t.Fatal("retried a failed read within the group")
	}
	r.groupFailures = nil
	leafOK(t, repo.s.PutNew(ctx, "packs/"+key, data))
	_, err = r.readPack(ctx, key)
	leafOK(t, err)
	if remote.arrivals.Load() != 2 {
		t.Fatal("next operation did not retry")
	}
}

func TestLeafLooseFileBudget(t *testing.T) {
	r, s, names, entries := leafFixture(t, syncWindow)
	marker, err := s.root.Create(restoreMarker)
	leafOK(t, err)
	defer marker.Close()
	s.marker = marker
	for _, name := range names {
		e := *entries[name]
		e.Path = "tree/extra/" + path.Base(name)
		names = append(names, e.Path)
		entries[e.Path] = &e
	}
	for _, dir := range []string{"tree", "tree/bucket", "tree/extra"} {
		entries[dir] = &model.Entry{Kind: "dir", Path: dir}
		names = append(names, dir)
	}
	slices.Sort(names)
	ctx := t.Context()
	plan, _, err := r.planLeaves(ctx, s, names, nil, entries)
	leafOK(t, err)
	if plan == nil {
		t.Skip("requires supported disk-backed destination")
	}
	pack := r.c.chunks[entries["tree/bucket/f00001"].Chunks[0]].pack
	check := func() {
		t.Helper()
		plan, n, err := r.planLeaves(ctx, s, names, nil, entries)
		leafOK(t, err)
		if len(plan) != 2 || n != syncWindow*2 || r.collect == nil {
			t.Fatalf("lost eligible plan: %d files", n)
		}
	}
	add := func(id string, size int64) {
		r.c.chunks[id] = location{pack: pack, size: size}
		name := fmt.Sprintf("tree/z%06d", len(names))
		entries[name] = &model.Entry{Kind: "file", Size: size, Chunks: []string{id}}
		names = append(names, name)
	}
	for range 2 {
		add("same", sharedByteLimit)
	}
	check()
	add("over", 1)
	check()
	if _, ok := r.collect[pack]["over"]; ok {
		t.Fatal("exceeded shared byte limit")
	}
	names = names[:len(names)-3]
	for i := range sharedChunkLimit {
		add(fmt.Sprint(i), 1)
	}
	check()
	add("extra", 1)
	check()
	if len(r.collect[pack]) != sharedChunkLimit {
		t.Fatal("exceeded shared entry limit")
	}
	s.resuming = true
	s.existing = map[string]bool{"tree": true}
	check()
	if len(r.collect[pack]) != sharedChunkLimit {
		t.Fatal("resumed reader exceeded the shared chunk limit")
	}
	s.existing[names[len(names)-2]] = true
	check()
	if _, ok := r.collect[pack]["extra"]; !ok {
		t.Fatal("published files took space in the resume cache")
	}
}

func TestLeafLooseFilesAfterEviction(t *testing.T) {
	repo := setup(t)
	dirEntry := func(name string) model.Entry {
		return model.Entry{Kind: "dir", Path: name, Mode: 0700, UID: os.Getuid(), GID: os.Getgid()}
	}
	entries := []model.Entry{dirEntry("tree")}
	want := map[string]string{}
	const folders = 7
	var packs []string
	for i := range folders {
		dir := fmt.Sprintf("tree/d%d", i)
		base, extra := fmt.Sprintf("base-%d", i), fmt.Sprintf("loose-%d", i)
		packs = append(packs, repo.chunks(t, base, extra))
		entries = append(entries, dirEntry(dir))
		for j := range syncWindow {
			name := fmt.Sprintf("%s/f%03d", dir, j)
			entries = append(entries, repo.file(name, base))
			want[name] = base
		}
		// Different chunks, same pack. More than one sync group of
		// loose files also exercises speculative reads in publishUnix.
		for j := range 64 {
			name := fmt.Sprintf("%s~%03d", dir, j)
			entries = append(entries, repo.file(name, extra))
			want[name] = extra
		}
	}
	id := repo.snapshot(t, "pc", "docs", 0, entries)
	remote := &metadataReads{Store: repo.s, gets: make(map[string]int), lists: make(map[string]int)}
	d := t.TempDir()
	var progress RestoreProgress
	leafOK(t, RestoreWithProgress(t.Context(), remote, repo.v, id, "", d, "", func(p RestoreProgress) { progress = p }, 2))
	if progress.FilesDone != len(want) || progress.FilesDone != progress.FilesTotal || progress.BytesDone != progress.BytesTotal || HasRestoreMarker(d) {
		t.Fatal(progress)
	}
	for _, k := range packs {
		if n := remote.gets["packs/"+k]; n != 1 {
			t.Fatalf("expected one read of %s, got %d", k, n)
		}
	}
	for name, body := range want {
		data, err := os.ReadFile(path.Join(d, name))
		leafOK(t, err)
		if string(data) != body {
			t.Fatalf("bad bytes for %s", name)
		}
	}
}

func TestLeafLooseFileRequiresVerifiedPack(t *testing.T) {
	repo := setup(t)
	key := repo.chunks(t, "selected", "other")
	ctx := t.Context()
	cat, err := readCatalog(ctx, repo.s, repo.v, 2)
	leafOK(t, err)
	id := repo.v.ID("chunk", []byte("selected"))
	other := repo.v.ID("chunk", []byte("other"))
	r := newBlockReader(repo.s, repo.v, cat, 2)
	r.collect = sharedChunks{key: {id: nil}}
	if cat.index == nil {
		cat.index = make(map[string]map[string]int64)
	}
	// Even a mismatch in a different chunk invalidates the entire pack.
	cat.index[key] = map[string]int64{id: 8, other: 4}
	if _, err := r.readPack(ctx, key); err == nil || r.collect[key][id] != nil {
		t.Fatal("retained bytes from a rejected pack")
	}
	cat.index[key][other] = 5
	got, err := r.readPack(ctx, key)
	leafOK(t, err)
	if _, ok := r.collect[key][other]; ok {
		t.Fatal("retained an unplanned chunk")
	}
	got[id][0] ^= 1
	if string(r.collect[key][id]) != "selected" {
		t.Fatal("retained a reference to the pack buffer")
	}
	fresh := newBlockReader(repo.s, repo.v, cat, 2)
	if fresh.collect != nil || fresh.collected != nil {
		t.Fatal("retained content across restores")
	}
}

// A 1% edit at file 819200 crosses both the original and the
// incremental pack boundary inside the same 4032-file directory.
func TestLeafDoubleBoundary(t *testing.T) {
	r, s, _, _ := leafFixture(t, 0)
	marker, err := s.root.Create(restoreMarker)
	leafOK(t, err)
	defer marker.Close()
	s.marker = marker
	names := []string{"tree"}
	entries := map[string]*model.Entry{"tree": {Kind: "dir"}}
	const width = 4032
	for d := 202; d <= 204; d++ {
		dir := fmt.Sprintf("tree/d%d", d)
		names = append(names, dir)
		entries[dir] = &model.Entry{Kind: "dir"}
		for i := d * width; i < (d+1)*width; i++ {
			name := fmt.Sprintf("%s/f%08d", dir, i)
			key := fmt.Sprint(i)
			pack := fmt.Sprintf("base-%d", i/8192)
			if i%100 == 0 {
				pack = fmt.Sprintf("edit-%d", i/100/8192)
			}
			r.c.chunks[key] = location{pack: pack, size: 32}
			entries[name] = &model.Entry{Kind: "file", Size: 32, Mode: 0600, Chunks: []string{key}}
			names = append(names, name)
		}
	}
	// Two directories without a double boundary establish filesystem support.
	control := slices.Concat(names[:width+2], names[2*width+3:])
	if _, n, err := r.planLeaves(t.Context(), s, control, nil, entries); err != nil {
		t.Fatal(err)
	} else if n == 0 {
		t.Skip("requires supported disk-backed destination")
	}
	plan, count, err := r.planLeaves(t.Context(), s, names, nil, entries)
	leafOK(t, err)
	if len(plan) != 3 || count != 3*width || plan["tree/d203"] == nil || !plan["tree/d203"].fullCache {
		t.Fatalf("planned %d directories with %d files", len(plan), count)
	}
}

func TestLargeLeafRunBudget(t *testing.T) {
	var dirs []string
	plan := make(map[string]*restoreLeaf)
	for i := range 128 {
		name := fmt.Sprint(i)
		dirs = append(dirs, name)
		plan[name] = &restoreLeaf{names: make([]string, 512)}
	}
	if largeLeafRun(dirs[:64], plan) || largeLeafRun(dirs[:127], plan) || !largeLeafRun(dirs, plan) {
		t.Fatal("unexpected sync window selection")
	}
}

func TestDenseLeafRestoreAndResume(t *testing.T) {
	if maxDenseBytes != syncBytes || maxDenseFile != maxSyncFile {
		t.Fatal("compact path must respect the same per-writer limits")
	}
	if os.Getenv("SOVREL_LARGE_TEST") != "1" {
		t.Skip("opt in with SOVREL_LARGE_TEST=1")
	}
	for _, size := range []int{8, 2048} {
		t.Run(fmt.Sprintf("%d-bytes", size), func(t *testing.T) { checkDenseLeafResume(t, size) })
	}
}

func checkDenseLeafResume(t *testing.T, size int) {
	const groups = 64
	const width = 1024
	repo := setup(t)
	packs := make([]string, 8)
	payload := make([]string, len(packs))
	for i := range packs {
		payload[i] = strings.Repeat(fmt.Sprintf("payload%d", i), size/8)
		packs[i] = repo.chunks(t, payload[i])
	}
	dir := func(name string) model.Entry {
		return model.Entry{Path: name, Kind: "dir", UID: os.Getuid(), GID: os.Getgid(), Mode: 0700}
	}
	pages := make([][]model.Entry, groups)
	for i := range groups {
		page := make([]model.Entry, 0, width+2)
		if i == 0 {
			page = append(page, dir("root"))
		}
		parent := fmt.Sprintf("root/d%02d", i)
		page = append(page, dir(parent))
		j := i * len(packs) / groups
		sample := repo.file("", payload[j])
		sample.PackRefs = []uint32{uint32(j)}
		for n := range width {
			sample.Path = fmt.Sprintf("%s/f%04d", parent, n)
			sample.Mode = []uint32{0400, 0600, 0640, 0644}[n%4]
			page = append(page, sample)
		}
		pages[i] = page
	}
	// A final short directory used to expand every preceding file.
	tail := repo.file("root/z/end", payload[len(payload)-1])
	tail.PackRefs = []uint32{uint32(len(packs) - 1)}
	pages[groups-1] = append(pages[groups-1], dir("root/z"), tail)
	id := pagedRestorePoint(t, repo, packs, pages...)
	var compact denseTree
	_, byName, err := walkRestoreTree(t.Context(), repo.s, repo.v, id, 2, false, nil, nil, &compact, nil)
	leafOK(t, err)
	if compact.count != groups*width+1 || len(byName) != groups+2 || len(compact.order) != groups+1 {
		t.Fatalf("unexpected layout: %d files, %d entries, %d groups", compact.count, len(byName), len(compact.order))
	}
	dest := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = RestoreWithProgress(ctx, repo.s, repo.v, id, "", dest, "", func(p RestoreProgress) {
		if p.FilesDone > 0 {
			cancel()
		}
	}, 4)
	if !errors.Is(err, context.Canceled) || !HasRestoreMarker(dest) {
		t.Fatalf("expected resumable cancellation: %v", err)
	}
	var final RestoreProgress
	leafOK(t, RestoreWithProgress(t.Context(), repo.s, repo.v, id, "", dest, "", func(p RestoreProgress) { final = p }, 2))
	if HasRestoreMarker(dest) || final.FilesDone != final.FilesTotal || final.BytesDone != final.BytesTotal {
		t.Fatal(final)
	}
	for i, page := range pages {
		for _, e := range page {
			if e.Kind != "file" {
				continue
			}
			filename := path.Join(dest, e.Path)
			b, err := os.ReadFile(filename)
			leafOK(t, err)
			st, err := os.Lstat(filename)
			leafOK(t, err)
			if string(b) != payload[i*len(packs)/groups] || uint32(st.Mode().Perm()) != e.Mode || !e.Mtime.Equal(st.ModTime()) {
				t.Fatalf("lost contents or metadata for %s", e.Path)
			}
		}
	}
}

func TestLeafCacheWidths(t *testing.T) {
	r, s, names, entries := leafFixture(t, 256)
	for _, n := range []int{3, 4, 5, 8, 9} {
		for i, name := range names {
			id := fmt.Sprintf("pack-%d", i%n)
			r.c.chunks[id] = location{pack: id, size: 7}
			entries[name].Chunks = []string{id}
		}
		for _, budget := range []uint64{0, 256 << 20, 1 << 30} {
			slots := packCapacity(budget, 8)
			if got := r.leafFits(names, entries, s, make([]string, slots)); got != (n <= slots) {
				t.Fatalf("%d packs, %d slots, fits=%v", n, slots, got)
			}
		}
	}
}
