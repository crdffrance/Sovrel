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
	for _, test := range []string{"success", "cancel", "sync", "space", "close", "collision", "extra", "swap", "rewrite", "parent", "staging"} {
		t.Run(test, func(t *testing.T) {
			r, s, names, entries := leafFixture(t, syncWindow+2)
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
			err := r.publishLeaf(ctx, s, dir, names, entries, progress, syncer, syncWindow)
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
					if string(b) != "content" || !info.ModTime().Equal(entries[name].Mtime) || info.Mode().Perm() != 0640 {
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
	check(0, nil)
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
		if i < restorePackSlots {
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
	check(0, nil)
	if r.collect != nil {
		t.Fatal("partial plan kept after fallback")
	}
	entries["tree/z"].Size = 7
	// An unrelated large file does not require the folder packs.
	r.c.chunks["other"] = location{pack: "other", size: 7}
	entries["tree/z"].Chunks = []string{"other"}
	check(2, nil)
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

// An interrupted selection still uses the per-file resume path. A fresh
// selection spanning many unrelated increments should use pack ordering
// when a directory-based traversal would evict and revisit the first pack.
func TestLeafFragmentedPacks(t *testing.T) {
	r, s, _, _ := leafFixture(t, 0)
	marker, err := s.root.Create(restoreMarker)
	leafOK(t, err)
	defer marker.Close()
	s.marker = marker
	entries := map[string]*model.Entry{"tree": {Kind: "dir"}}
	names := []string{"tree"}
	for i := range 6 {
		dir := fmt.Sprintf("tree/d%d", i)
		names = append(names, dir)
		entries[dir] = &model.Entry{Kind: "dir", Path: dir}
		key := fmt.Sprintf("p%d", i%5)
		r.c.chunks[key] = location{pack: key, size: 7}
		for j := range minLeafFiles {
			name := fmt.Sprintf("%s/f%04d", dir, j)
			names = append(names, name)
			entries[name] = &model.Entry{Kind: "file", Size: 7, Mode: 0600, Chunks: []string{key}}
		}
	}
	plan, n, err := r.planLeaves(t.Context(), s, names, nil, entries)
	leafOK(t, err)
	if plan != nil || n != 0 {
		t.Fatal("would reload evicted packs")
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
	check := func(want bool) {
		t.Helper()
		plan, n, err := r.planLeaves(ctx, s, names, nil, entries)
		leafOK(t, err)
		if want && (len(plan) != 2 || n != syncWindow*2 || r.collect == nil) {
			t.Fatalf("lost eligible plan: %d files", n)
		}
		if !want && (plan != nil || n != 0 || r.collect != nil) {
			t.Fatal("over-budget plan retained")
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
	check(true)
	add("over", 1)
	check(false)
	names = names[:len(names)-3]
	for i := range sharedChunkLimit {
		add(fmt.Sprint(i), 1)
	}
	check(true)
	add("extra", 1)
	check(false)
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
