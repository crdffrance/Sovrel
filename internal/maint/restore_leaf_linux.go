//go:build linux && (amd64 || arm64)

package maint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
)

// Only whole sibling runs are eligible. Limit each writer to one directory
// and the same byte/descriptor budget as ordinary grouped restore.
// Even a wide fan-out uses the same fixed descriptor windows and total
// byte budget. At 16K files each writer retains at most 512 KiB of inode
// identities. Larger or heavily fragmented runs use ordinary publication.
const maxLeafFiles = 16384
const minLeafFiles = 128

// A few loose files often share a pack with an otherwise regular tree.
// Limit both the retained bytes and the number of map entries.
const sharedChunkLimit = 2048
const sharedByteLimit = 4 << 20

func (r *blockReader) planLeaves(ctx context.Context, s *restoreState, names []string, outputs map[string]string, entries map[string]*model.Entry) (map[string]*restoreLeaf, int, error) {
	r.collect = nil
	if s.resuming || outputs != nil || r.workers < 2 || len(names) < 2*syncWindow || !supportsSyncGroups(s) {
		return nil, 0, nil
	}
	var fs unix.Statfs_t
	if unix.Fstatfs(int(s.marker.Fd()), &fs) != nil {
		return nil, 0, nil
	}
	switch fs.Type {
	case unix.BTRFS_SUPER_MAGIC, unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.OVERLAYFS_SUPER_MAGIC:
	default:
		return nil, 0, nil
	}
	// Check support for no-replace renames without changing any names.
	root, err := s.root.Open(".")
	if err != nil {
		return nil, 0, err
	}
	fd := int(root.Fd())
	err = unix.Renameat2(fd, restoreMarker, fd, restoreMarker, unix.RENAME_NOREPLACE)
	root.Close()
	if err != unix.EEXIST {
		return nil, 0, nil
	}
	planned := make(map[string]*restoreLeaf)
	// Do not cycle through more packs than the verified cache can hold.
	seen := make(map[string]bool)
	var recent [restorePackSlots]string
	var prev, before *restoreLeaf
	count, regular := 0, 0
	for i := 0; i < len(names); {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		dir := path.Dir(names[i])
		start := i
		for i < len(names) && path.Dir(names[i]) == dir && i-start <= maxLeafFiles {
			if entries[names[i]].Kind == "file" {
				regular++
			}
			i++
		}
		if i-start < minLeafFiles || i-start > maxLeafFiles || dir == "." || path.Dir(dir) == "." {
			continue
		}
		// A leaf and its parent must both occur in the selected output. A
		// nested directory or a split run cannot be published independently.
		if start > 0 && strings.HasPrefix(names[start-1], dir+"/") || i < len(names) && strings.HasPrefix(names[i], dir+"/") {
			continue
		}
		if _, ok := slices.BinarySearch(names, dir); !ok {
			continue
		}
		if _, ok := slices.BinarySearch(names, path.Dir(dir)); !ok {
			continue
		}
		var packs [restorePackSlots]string
		if r.leafFits(names[start:i], entries, s, &packs) {
			leaf := &restoreLeaf{names: names[start:i], fullCache: packs[len(packs)-1] != ""}
			for _, pack := range packs {
				if pack == "" {
					break
				}
				j := slices.Index(recent[:], pack)
				if j < 0 {
					if seen[pack] {
						return nil, 0, nil
					}
					// Both writers can be waiting on the same pack. Let
					// the idle slot start one new pack up to two folders
					// ahead. Skip hints for densely interleaved runs.
					if before != nil && before.ahead == "" && prev.ahead == "" {
						before.ahead = pack
					}
					seen[pack] = true
					j = len(recent) - 1
				}
				copy(recent[1:j+1], recent[:j])
				recent[0] = pack
			}
			planned[dir] = leaf
			before, prev = prev, leaf
			count += i - start
		}
	}
	if len(planned) < 2 {
		return nil, 0, nil
	}
	if regular > count {
		var shared sharedChunks
		var bytes int64
		var keys int
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			e := entries[name]
			if e.Kind != "file" || planned[path.Dir(name)] != nil {
				continue
			}
			for _, id := range e.Chunks {
				loc := r.c.at(id)
				if !seen[loc.pack] {
					continue
				}
				if len(e.Chunks) != 1 || loc.size <= 0 || loc.size != e.Size {
					return nil, 0, nil
				}
				if _, exists := shared[loc.pack][id]; exists {
					continue
				}
				if keys >= sharedChunkLimit || loc.size > sharedByteLimit-bytes {
					return nil, 0, nil
				}
				if shared == nil {
					shared = make(sharedChunks)
				}
				if shared[loc.pack] == nil {
					shared[loc.pack] = make(map[string][]byte)
				}
				shared[loc.pack][id] = nil
				bytes += loc.size
				keys++
			}
		}
		r.collect = shared
	}
	return planned, count, nil
}

func (r *blockReader) leafFits(names []string, entries map[string]*model.Entry, s *restoreState, packs *[restorePackSlots]string) bool {
	var bytes int64
	n := 0
	for _, name := range names {
		e := entries[name]
		if e.Kind != "file" || s.linkTargets[name] || e.Size > maxSyncFile || len(e.Chunks) > 1 || e.Mode&0400 == 0 {
			return false
		}
		bytes += e.Size
		if bytes > syncBytes {
			return false
		}
		// Both the original data and a later edit may cross a pack
		// boundary inside the same directory. Allow the full cache.
		if len(e.Chunks) != 0 {
			pack := r.c.at(e.Chunks[0]).pack
			if !slices.Contains(packs[:n], pack) {
				if n == len(packs) {
					return false
				}
				packs[n] = pack
				n++
			}
		}
	}
	return true
}

func (r *blockReader) leafName(s *restoreState, dir string) string {
	return ".sovrel-part-dir-" + r.v.ID("local/leaf-v1", []byte(s.tag+"\x00"+dir))
}

// Only split the sync window on large runs. Keeping full windows on
// shorter runs avoids doubling the number of sync groups for little overlap.
func largeLeafRun(dirs []string, plan map[string]*restoreLeaf) bool {
	const threshold = 1 << 16
	total := 0
	for _, dir := range dirs {
		total += len(plan[dir].names)
		if total >= threshold {
			return true
		}
	}
	return false
}

func (r *blockReader) publishLeaves(ctx context.Context, s *restoreState, dirs []string, plan map[string]*restoreLeaf, entries map[string]*model.Entry, progress *restoreProgress) error {
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// This phase has exclusive use of the restore reader until wg.Wait.
	r.groupFailures = make(map[string]error)
	// Do not evict chunks from a directory using every cache slot.
	// Ordinary writers and read-ahead may still run together.
	var cacheUse sync.RWMutex
	var next atomic.Int64
	warm := make(chan struct{}, 1)
	var wg sync.WaitGroup
	// Use more independent sibling directories without increasing the
	// maximum of 512 staged file descriptors. Retain the original limits
	// on machines with less RAM, CPU or available descriptors.
	n := 2
	var lim unix.Rlimit
	if r.workers >= 4 && runtime.GOMAXPROCS(0) >= 4 && largeLeafRun(dirs, plan) &&
		unix.Getrlimit(unix.RLIMIT_NOFILE, &lim) == nil && lim.Cur >= 4*syncWindow && parallel.MemoryBudget() >= 512<<20 {
		n = 4
	}
	window := 2 * syncWindow / n
	var closing [4]error
	for k := range n {
		wg.Go(func() {
			q := newFileSync(window)
			if q != nil {
				defer func() { closing[k] = q.close() }()
			}
			for run.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(dirs) {
					return
				}
				dir := dirs[i]
				leaf := plan[dir]
				if key := leaf.ahead; key != "" && !leaf.fullCache && r.slowPack.Load() {
					select {
					case warm <- struct{}{}:
						wg.Go(func() {
							defer func() { <-warm }()
							cacheUse.RLock()
							defer cacheUse.RUnlock()
							if run.Err() != nil {
								return
							}
							if _, err := r.readPack(run, key); err != nil && run.Err() == nil {
								cancel(failIntegrity(run, r.s, r.v, err))
							}
						})
					default:
					}
				}
				var gate sync.Locker = cacheUse.RLocker()
				if leaf.fullCache {
					gate = &cacheUse
				}
				gate.Lock()
				err := run.Err()
				if err == nil {
					err = r.publishLeaf(run, s, dir, leaf.names, entries, progress, q, window)
				}
				gate.Unlock()
				if err != nil {
					cancel(fmt.Errorf("%s: %w", dir, err))
					return
				}
			}
		})
	}
	wg.Wait()
	r.groupFailures = nil
	r.collected, r.collect = r.collect, nil
	return errors.Join(context.Cause(run), errors.Join(closing[:]...))
}

// Record the post-metadata change time too. An inode number alone cannot
// distinguish a recycled inode or an in-place, same-length write.
type leafIdentity struct {
	dev, ino uint64
	changed  unix.Timespec
}

func leafID(st *unix.Stat_t) leafIdentity {
	return leafIdentity{st.Dev, st.Ino, st.Ctim}
}

func privateDir(f *os.File) bool {
	var st unix.Stat_t
	return unix.Fstat(int(f.Fd()), &st) == nil && int(st.Uid) == os.Geteuid() && st.Mode&0077 == 0
}

func openLeaf(parent *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func sameLeaf(parent *os.File, name string, base *os.File) error {
	var st, actual unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if err := unix.Fstat(int(base.Fd()), &actual); err != nil {
		return err
	}
	if st.Ino != actual.Ino || st.Dev != actual.Dev || st.Mode&unix.S_IFMT != unix.S_IFDIR || !privateDir(base) {
		return errors.New("private restore directory changed")
	}
	return nil
}

func (r *blockReader) publishLeaf(ctx context.Context, s *restoreState, dir string, names []string, entries map[string]*model.Entry, progress *restoreProgress, q fileSyncer, window int) (result error) {
	parent, err := anchor(s.root, path.Dir(dir), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	fd := int(parent.Fd())
	if q == nil || !privateDir(parent) {
		if err := unix.Mkdirat(fd, path.Base(dir), 0700); err != nil {
			return err
		}
		for _, name := range names {
			if err := r.restoreOne(ctx, s.root, restoreFile{name, entries[name]}, progress, s); err != nil {
				return err
			}
			progress.fileDone()
		}
		return nil
	}
	tmp := r.leafName(s, dir)
	if err := unix.Mkdirat(fd, tmp, 0700); err != nil {
		return err
	}
	base, err := openLeaf(parent, tmp)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, base.Close()) }()
	if !privateDir(base) {
		return errors.New("restore staging directory is not private")
	}
	// A failure leaves only the keyed staging directory. A resumed
	// restore imports its verified files via the ordinary partial-file path.
	original := make([]leafIdentity, len(names))
	var bytes int64
	for i := 0; i < len(names); i += window {
		end := min(len(names), i+window)
		var syncDir func() error
		if end == len(names) {
			syncDir = base.Sync
		}
		if err := r.writeLeafBatch(ctx, base, names[i:end], entries, q, original[i:end], syncDir); err != nil {
			return err
		}
	}
	// Reopen both directories after the sync wait. Do not rely on cached
	// directory entries from a handle opened before the writes.
	now, err := anchor(s.root, path.Dir(dir), false)
	if err != nil {
		return err
	}
	defer now.Close()
	a, err := now.Stat()
	if err != nil {
		return err
	}
	b, err := parent.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(a, b) || !privateDir(now) {
		return errors.New("restore parent changed")
	}
	if err := sameLeaf(parent, tmp, base); err != nil {
		return err
	}
	var before, after unix.Stat_t
	if err := unix.Fstat(int(base.Fd()), &before); err != nil {
		return err
	}
	if err := checkLeafMembers(parent, tmp, names); err != nil {
		return err
	}
	var st unix.Stat_t
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := unix.Fstatat(int(base.Fd()), path.Base(name), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if leafID(&st) != original[i] || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size != entries[name].Size {
			return fmt.Errorf("staged file changed: %s", name)
		}
		bytes += st.Size
	}
	if err := sameLeaf(parent, tmp, base); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.Fstat(int(base.Fd()), &after); err != nil {
		return err
	}
	if leafID(&before) != leafID(&after) {
		return errors.New("restore staging contents changed")
	}
	if err := unix.Renameat2(fd, tmp, fd, path.Base(dir), unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	progress.folderDone(len(names), bytes)
	return nil
}

func checkLeafMembers(parent *os.File, tmp string, names []string) error {
	dir, err := openLeaf(parent, tmp)
	if err != nil {
		return err
	}
	defer dir.Close()
	// Every expected file is checked by name and inode below. A count
	// mismatch also rejects unexpected entries without unbounded reads.
	members, err := dir.Readdirnames(len(names) + 1)
	if err != nil {
		return err
	}
	if len(members) != len(names) {
		return fmt.Errorf("unexpected staged directory size: %d, want %d", len(members), len(names))
	}
	return nil
}

func (r *blockReader) writeLeafBatch(ctx context.Context, base *os.File, names []string, entries map[string]*model.Entry, q fileSyncer, original []leafIdentity, syncDir func() error) (result error) {
	group := make([]pendingFile, len(names))
	defer func() {
		for _, p := range group {
			if p.out != nil {
				result = errors.Join(result, p.out.Close())
			}
		}
	}()
	fd := int(base.Fd())
	var silent restoreProgress
	var st unix.Stat_t
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := entries[name]
		local := path.Base(name)
		x, err := unix.Openat(fd, local, unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_CREAT|unix.O_WRONLY|unix.O_EXCL, 0600)
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(x), local)
		group[i] = pendingFile{out: f, name: local}
		if err := r.writeFile(ctx, f, *e, &silent); err != nil {
			return err
		}
		if err := fileMetadata(ctx, base, local, f, *e); err != nil {
			return err
		}
		if err := unix.Fstat(x, &st); err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size != e.Size {
			return fmt.Errorf("invalid staged file: %s", name)
		}
		original[i] = leafID(&st)
	}
	return syncLeafBatch(ctx, group, q, syncDir)
}

// Every directory entry now exists and all data and metadata writes are
// complete. On the last batch, overlap the directory sync with the file
// syncs. Drain both even on failure. The caller closes the files and
// revalidates the directory and its children before the no-replace rename.
func syncLeafBatch(ctx context.Context, group []pendingFile, q fileSyncer, syncDir func() error) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if syncDir != nil {
		done := make(chan error, 1)
		go func() { done <- syncDir() }()
		defer func() {
			if err := <-done; err != nil {
				result = errors.Join(result, fmt.Errorf("sync staged directory: %w", err))
			}
			if err := ctx.Err(); err != nil && !errors.Is(result, err) {
				result = errors.Join(result, err)
			}
		}()
	}
	n, err := q.sync(group)
	if err != nil {
		return err
	}
	for _, p := range group[n:] {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := p.out.Sync(); err != nil {
			return fmt.Errorf("sync %s: %w", p.name, err)
		}
	}
	return nil
}

// Recover only the staging directory for this exact marker and output.
// Authenticate every member before moving anything. A second interruption
// may leave some verified files already in their normal partial slots.
func (r *blockReader) recoverLeaf(ctx context.Context, parent *os.File, s *restoreState, dir string, names []string, entries map[string]*model.Entry) (result error) {
	tmp := r.leafName(s, dir)
	base, err := openLeaf(parent, tmp)
	if err == unix.ENOENT {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, base.Close()) }()
	if !privateDir(base) || !privateDir(parent) {
		return errors.New("unsafe interrupted restore directory")
	}
	dest, err := openLeaf(parent, path.Base(dir))
	if err != nil {
		return err
	}
	defer dest.Close()
	if !privateDir(dest) {
		return errors.New("unsafe restore destination directory")
	}
	members, err := base.Readdirnames(maxLeafFiles + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(members) > maxLeafFiles {
		return errors.New("too many interrupted files")
	}
	var scratch []byte
	ids := make([]leafIdentity, len(members))
	from, to := int(base.Fd()), int(dest.Fd())
	for i, name := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		output := path.Join(dir, name)
		e := entries[output]
		if _, ok := slices.BinarySearch(names, output); !ok || e == nil || e.Kind != "file" || e.Size > maxSyncFile || len(e.Chunks) > 1 || s.existing[output] {
			return fmt.Errorf("unexpected interrupted file %q", output)
		}
		var entry unix.Stat_t
		if err := unix.Fstatat(from, name, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if entry.Mode&unix.S_IFMT != unix.S_IFREG || entry.Nlink != 1 || entry.Size > e.Size {
			return fmt.Errorf("unsafe interrupted file %q", output)
		}
		x, err := unix.Openat(from, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(x), name)
		var st unix.Stat_t
		err = unix.Fstat(x, &st)
		if err == nil && (leafID(&entry) != leafID(&st) || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size > e.Size) {
			err = fmt.Errorf("unsafe interrupted file %q", output)
		}
		if err == nil {
			_, err = checkFile(ctx, f, *e, r.v, r.c, &scratch, &partialCopy{reader: r, out: io.Discard})
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		ids[i] = leafID(&st)
	}
	if err := sameLeaf(parent, tmp, base); err != nil {
		return err
	}
	if err := sameLeaf(parent, path.Base(dir), dest); err != nil {
		return err
	}
	for i, name := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Fstatat(from, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if leafID(&st) != ids[i] || st.Nlink != 1 || st.Mode&unix.S_IFMT != unix.S_IFREG {
			return errors.New("interrupted file changed")
		}
		slot := s.partialNames(r.v, path.Join(dir, name))[0]
		if err := unix.Renameat2(from, name, to, path.Base(slot), unix.RENAME_NOREPLACE); err != nil {
			return err
		}
	}
	if err := sameLeaf(parent, tmp, base); err != nil {
		return err
	}
	return unix.Unlinkat(int(parent.Fd()), tmp, unix.AT_REMOVEDIR)
}
