//go:build linux && (amd64 || arm64)

package maint

import (
	"bytes"
	"context"
	"encoding/hex"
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
	"time"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
)

// Only whole sibling runs are eligible. Limit each writer to one directory
// and the same byte/descriptor budget as ordinary grouped restore.
// Even a wide fan-out uses the same fixed descriptor windows and total
// byte budget. At 16K files each writer retains at most 512 KiB of inode
// identities. Larger or heavily fragmented runs use ordinary publication.
const maxLeafFiles = maxDenseFiles
const minLeafFiles = minDenseFiles

// A few loose files often share a pack with an otherwise regular tree.
// Limit both the retained bytes and the number of map entries.
const sharedChunkLimit = 2048
const sharedByteLimit = 4 << 20

func (r *blockReader) planLeaves(ctx context.Context, s *restoreState, names []string, outputs map[string]string, entries map[string]*model.Entry) (map[string]*restoreLeaf, int, error) {
	r.collect = nil
	if (s.resuming && s.existing == nil) || outputs != nil || r.workers < 2 || len(names) < 2*syncWindow || !supportsSyncGroups(s) {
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
	slots := packCapacity(parallel.MemoryBudget(), r.workers)
	var recent [2 * restorePackSlots]string
	var prev, before *restoreLeaf
	count, regular := 0, 0
	add := func(dir string, files []string, packs []string) bool {
		// Check the whole transition before committing hints or LRU state.
		trial := recent
		var hint string
		need := false
		leaf := &restoreLeaf{names: files, fullCache: packs[restorePackSlots-1] != ""}
		for _, pack := range packs {
			if pack == "" {
				break
			}
			j := slices.Index(trial[:slots], pack)
			if j >= restorePackSlots {
				need = true
			}
			if j < 0 {
				if seen[pack] {
					return false
				}
				// Both writers can be waiting on the same pack. Let
				// the idle slot start one new pack up to two folders
				// ahead. Skip hints for densely interleaved runs.
				if before != nil && before.ahead == "" && prev.ahead == "" && hint == "" {
					hint = pack
				}
				j = slots - 1
			}
			copy(trial[1:j+1], trial[:j])
			trial[0] = pack
		}
		recent = trial
		if hint != "" {
			before.ahead = hint
		}
		for i, pack := range packs {
			if pack == "" {
				break
			}
			seen[pack] = true
			if need || i >= restorePackSlots {
				r.cacheSize = slots
			}
		}
		planned[dir] = leaf
		before, prev = prev, leaf
		count += len(files)
		return true
	}
	if d := s.dense; d != nil {
		for _, dir := range d.order {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			folder := d.folders[dir]
			var packs [2 * restorePackSlots]string
			n := 0
			for _, file := range folder.files {
				loc, ok := r.c.findKey(file.id)
				if !ok || loc.size != int64(file.size) {
					return nil, 0, errors.New("changed compact catalog")
				}
				if !slices.Contains(packs[:n], loc.pack) {
					if n == slots {
						return nil, 0, nil
					}
					packs[n] = loc.pack
					n++
				}
			}
			if !add(dir, folder.names, packs[:slots]) {
				return nil, 0, nil
			}
		}
		return planned, count, nil
	}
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
		// On resume, group only untouched siblings. Never bypass recovery of a
		// staged folder, a published child or either of its partial slots.
		// A later collision still fails at exclusive mkdir or no-replace rename.
		if s.resuming {
			if s.existing[dir] || slices.ContainsFunc(names[start:i], func(name string) bool { return s.existing[name] }) {
				continue
			}
			tmp := path.Join(path.Dir(dir), r.leafName(s, dir))
			if _, err := s.root.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		var packs [2 * restorePackSlots]string
		if r.leafFits(names[start:i], entries, s, packs[:slots]) {
			// A fragmented directory falls back independently of its siblings.
			add(dir, names[start:i], packs[:slots])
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
			if e.Kind != "file" || planned[path.Dir(name)] != nil || s.existing[name] {
				continue
			}
			for _, id := range e.Chunks {
				loc := r.c.at(id)
				if !seen[loc.pack] {
					continue
				}
				if len(e.Chunks) != 1 || loc.size <= 0 || loc.size != e.Size {
					continue
				}
				if _, exists := shared[loc.pack][id]; exists {
					continue
				}
				if keys >= sharedChunkLimit || loc.size > sharedByteLimit-bytes {
					// Uncollected files still use the ordinary verified reader.
					continue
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

func (r *blockReader) leafFits(names []string, entries map[string]*model.Entry, s *restoreState, packs []string) bool {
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

// On Btrfs, pair writers in a full window only for tiny ordered files.
// For larger payloads, limit each sync burst to 128 files. Independent
// directories can make progress while another queue waits on storage.
// Both layouts keep the same bound of 512 staged file descriptors.
func largeLeafWriters(d *denseTree, btrfs bool) (directories int, paired bool) {
	if btrfs && d != nil && d.count > 0 && d.bytes <= int64(d.count)*512 {
		return 2, true
	}
	return 4, false
}

func (r *blockReader) publishLeaves(ctx context.Context, s *restoreState, dirs []string, plan map[string]*restoreLeaf, entries map[string]*model.Entry, progress *restoreProgress) error {
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// This phase has exclusive use of the restore reader until wg.Wait.
	r.groupFailures = make(map[string]error)
	// Do not evict chunks from a directory using every cache slot.
	// Ordinary writers and read-ahead may still run together.
	var cacheUse sync.RWMutex
	var next, published atomic.Int64
	paced := largeBtrfsTarget(s.dense, s.marker)
	warm := make(chan struct{}, 1)
	var wg sync.WaitGroup
	n, split := 2, false
	var lim unix.Rlimit
	// Independent queues can overlap staging with another directory's
	// mandatory sync even on two CPUs. Preserve the full window for very
	// small payloads where extra sync submissions dominate.
	medium := s.dense != nil && s.dense.count >= 16384 && s.dense.bytes > int64(s.dense.count)*512 && len(dirs) >= 4
	cpus := runtime.GOMAXPROCS(0)
	if r.workers >= 4 && (cpus >= 2 && medium || cpus >= 4 && largeLeafRun(dirs, plan)) &&
		unix.Getrlimit(unix.RLIMIT_NOFILE, &lim) == nil && lim.Cur >= 4*syncWindow && parallel.MemoryBudget() >= 512<<20 {
		var fs unix.Statfs_t
		btrfs := s.marker != nil && unix.Fstatfs(int(s.marker.Fd()), &fs) == nil && fs.Type == unix.BTRFS_SUPER_MAGIC
		n, split = largeLeafWriters(s.dense, btrfs)
	}
	window := 2 * syncWindow / n
	prepare := n == 2 && s.dense != nil && r.writers == nil && s.dense.count >= 1<<16 &&
		s.dense.bytes <= int64(s.dense.count)*512 && parallel.MemoryBudget() >= 512<<20
	var pressure leafPressure
	var closing [4]error
	for k := range n {
		wg.Go(func() {
			q := newFileSync(window)
			writer := leafWriter{queue: q, window: window, split: split}
			// Scratch is exclusive to this worker until publication and all
			// split stages return. No pack aliases survive into the next leaf.
			var scratch leafScratch
			writer.scratch = &scratch
			// A transaction stall can pause every Btrfs writer together.
			// Do not turn it into twice as many sync groups on the
			// already bounded two-lane tiny-file path.
			if paced && n == 4 {
				writer.pressure = &pressure
				writer.secondary = k >= 2
			}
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
				current := writer
				// Even a light leaf used to hold a shared lock through every
				// fsync, blocking an adjacent leaf that needs the full cache.
				if err == nil && prepare && q != nil && len(leaf.names) > window {
					current.prepared, err = scratch.prepare(run, r, s.dense.folders[dir])
				}
				// Only copied, authenticated data is independent of pack eviction.
				if current.prepared != nil {
					gate.Unlock()
					err = r.publishLeaf(run, s, dir, leaf.names, entries, progress, current)
				} else {
					if err == nil {
						err = r.publishLeaf(run, s, dir, leaf.names, entries, progress, current)
					}
					gate.Unlock()
				}
				if err != nil {
					cancel(fmt.Errorf("%s: %w", dir, err))
					return
				}
				if paced {
					added := int64(len(leaf.names))
					done := published.Add(added)
					if needsReservationCheck(done, added, int64(s.dense.count)) && run.Err() == nil {
						hintBtrfsCommit(s.marker, false)
					}
				}
			}
		})
	}
	wg.Wait()
	r.groupFailures = nil
	r.collected, r.collect = r.collect, nil
	if err := errors.Join(context.Cause(run), errors.Join(closing[:]...)); err != nil {
		return err
	}
	if w, ok := ctx.Value(restoreWritebackKey{}).(*restoreWriteback); ok && paced {
		w.pin(s.root)
	}
	return nil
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

// Each directory owns its sync queue. Staging helpers never call the queue.
type leafWriter struct {
	scratch   *leafScratch
	prepared  [][]byte
	pressure  *leafPressure
	secondary bool
	queue     fileSyncer
	window    int
	split     bool
}

func (r *blockReader) publishLeaf(ctx context.Context, s *restoreState, dir string, names []string, entries map[string]*model.Entry, progress *restoreProgress, writer leafWriter) (result error) {
	window := writer.window
	parent, err := anchor(s.root, path.Dir(dir), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	fd := int(parent.Fd())
	var records []denseFile
	if s.dense != nil {
		records = s.dense.folders[dir].files
	}
	if writer.queue == nil || !privateDir(parent) {
		if records != nil {
			entries = make(map[string]*model.Entry, len(names))
			s.dense.folders[dir].expand(entries)
		}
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
	scratch := writer.scratch
	if scratch == nil {
		scratch = new(leafScratch)
	}
	scratch.identities = slices.Grow(scratch.identities[:0], len(names))[:len(names)]
	size := min(window, len(names))
	scratch.pending = slices.Grow(scratch.pending[:0], size)[:size]
	original, group := scratch.identities, scratch.pending
	defer clear(group)
	var bytes int64
	for i := 0; i < len(names); {
		size := window
		limited := writer.pressure != nil && writer.pressure.constrained(time.Now())
		if limited {
			size = min(window, 64)
		}
		end := min(len(names), i+size)
		var syncDir func() error
		if end == len(names) {
			syncDir = base.Sync
		}
		var batch []denseFile
		if records != nil {
			batch = records[i:end]
		}
		if limited && writer.secondary {
			writer.pressure.lane.Lock()
		}
		start := time.Now()
		batchWriter := writer
		batchWriter.split = writer.split && !limited
		if writer.prepared != nil {
			batchWriter.prepared = writer.prepared[i:end]
		}
		err := r.writeLeafBatch(ctx, base, names[i:end], entries, batchWriter, original[i:end], group[:end-i], syncDir, batch)
		if limited && writer.secondary {
			writer.pressure.lane.Unlock()
		}
		if writer.pressure != nil && err == nil {
			now := time.Now()
			writer.pressure.observe(now, now.Sub(start))
		}
		i = end
		if err != nil {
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
		var size int64
		if records != nil {
			size = int64(records[i].size)
		} else {
			size = entries[name].Size
		}
		if leafID(&st) != original[i] || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size != size {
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

func (r *blockReader) writeLeafBatch(ctx context.Context, base *os.File, names []string, entries map[string]*model.Entry, writer leafWriter, original []leafIdentity, group []pendingFile, syncDir func() error, records []denseFile) (result error) {
	// Once both halves have joined, close every opened descriptor. An error
	// in either half can leave a hole followed by another open file.
	defer func() {
		for i := range group {
			if group[i].rawPlusOne != 0 {
				if err := unix.Close(group[i].rawPlusOne - 1); err != nil {
					result = errors.Join(result, err)
				}
				group[i] = pendingFile{}
			} else if f := group[i].out; f != nil {
				if err := f.Close(); err != nil {
					result = errors.Join(result, err)
				}
				group[i] = pendingFile{}
			}
		}
	}()
	_, native := writer.queue.(*aioSync)
	fd := int(base.Fd())
	// Each writer owns disjoint slots. Its scratch entry and chunk buffer
	// are local to the call, including on partial or failed writes.
	stageRange := func(ctx context.Context, lo, hi int) error {
		var silent restoreProgress
		var entry model.Entry
		var chunk [1]string
		var one denseCursor
		var st unix.Stat_t
		for i := lo; i < hi; i++ {
			name := names[i]
			if err := ctx.Err(); err != nil {
				return err
			}
			var e *model.Entry
			if records != nil && r.writers == nil {
				entry = records[i].metadata(name)
				e = &entry
			} else if records != nil {
				entry = records[i].entry(name, chunk[:])
				e = &entry
			} else {
				e = entries[name]
			}
			local := path.Base(name)
			x, err := unix.Openat(fd, local, unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_CREAT|unix.O_WRONLY|unix.O_EXCL, 0600)
			if err != nil {
				return err
			}
			// Only the native queue accepts raw descriptors. Remember ownership
			// before writing and retain the descriptor until all syncs complete.
			if native && records != nil && r.writers == nil && e.Mode == 0600 {
				group[i] = pendingFile{rawPlusOne: x + 1, name: local}
				if err := one.output(ctx, r, leafFD(x), records, i, writer.prepared); err != nil {
					return err
				}
				if err := setDescriptorTimes(base, local, x, *e); err != nil {
					return err
				}
				if err := unix.Fstat(x, &st); err != nil {
					return err
				}
				if st.Mode&07777 != 0600 || int(st.Uid) != e.UID || int(st.Gid) != e.GID {
					// Transfer ownership when a restrictive umask or inherited group
					// requires the full metadata path.
					f := os.NewFile(uintptr(x), local)
					group[i] = pendingFile{out: f, name: local}
					if err := fileMetadata(ctx, base, local, f, *e); err != nil {
						return err
					}
					if err := unix.Fstat(x, &st); err != nil {
						return err
					}
				}
			} else {
				f := os.NewFile(uintptr(x), local)
				group[i] = pendingFile{out: f, name: local}
				if records != nil && r.writers == nil {
					err = one.output(ctx, r, f, records, i, writer.prepared)
				} else {
					err = r.writeFile(ctx, f, *e, &silent)
				}
				if err != nil {
					return err
				}
				if err := stageLeafMetadata(ctx, base, local, f, e, &st); err != nil {
					return err
				}
			}
			if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size != e.Size {
				return fmt.Errorf("invalid staged file: %s", name)
			}
			original[i] = leafID(&st)
		}
		return nil
	}

	var t time.Time
	if r.measure != nil {
		t = time.Now()
	}
	if writer.split && len(group) >= minLeafFiles {
		mid := len(group) / 2
		run, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		stage := func(lo, hi int) {
			if err := stageRange(run, lo, hi); err != nil {
				cancel(err)
			}
		}
		var wg sync.WaitGroup
		wg.Go(func() { stage(mid, len(group)) })
		stage(0, mid)
		wg.Wait()
		if err := context.Cause(run); err != nil {
			return err
		}
	} else if err := stageRange(ctx, 0, len(group)); err != nil {
		return err
	}
	if m := r.measure; m != nil {
		m.staged.Add(int64(time.Since(t)))
		m.batches.Add(1)
		syncStart := time.Now()
		defer func() { m.synced.Add(int64(time.Since(syncStart))) }()
	}
	return syncLeafBatch(ctx, group, writer.queue, syncDir)
}

// Exclusive creation requests 0600. A restrictive umask or inherited group
// can change the result, so never infer ownership or mode from the parent.
// For a private file with no extended metadata, the mandatory identity stat
// after setting the timestamp can also prove that no chmod/chown is needed.
// Otherwise use the standard metadata path and record the final ctime again.
func stageLeafMetadata(ctx context.Context, base *os.File, name string, f *os.File, e *model.Entry, st *unix.Stat_t) error {
	fd := int(f.Fd())
	if e.Mode == 0600 && len(e.Attributes) == 0 {
		if err := setFileTimes(base, name, f, *e); err != nil {
			return err
		}
		if err := unix.Fstat(fd, st); err != nil {
			return err
		}
		if st.Mode&07777 == 0600 && int(st.Uid) == e.UID && int(st.Gid) == e.GID {
			return nil
		}
	}
	if err := fileMetadata(ctx, base, name, f, *e); err != nil {
		return err
	}
	return unix.Fstat(fd, st)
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
		var err error
		if p.rawPlusOne != 0 {
			for {
				err = unix.Fsync(p.rawPlusOne - 1)
				if err != unix.EINTR {
					break
				}
			}
		} else {
			err = p.out.Sync()
		}
		if err != nil {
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

// A batch lane may reuse its last authenticated pack without a global LRU
// lookup per file. Never retain a pack across batches or accept a partial pack.
type denseCursor struct {
	pack   string
	chunks map[string][]byte
}

func (c *denseCursor) write(ctx context.Context, r *blockReader, out io.Writer, file *denseFile) error {
	loc, ok := r.c.findKey(file.id)
	if !ok || loc.size != int64(file.size) || loc.size == 0 {
		return failIntegrity(ctx, r.s, r.v, errors.New("changed compact catalog"))
	}
	if c.chunks == nil || c.pack != loc.pack {
		chunks, err := r.readPack(ctx, loc.pack)
		if err != nil {
			return failIntegrity(ctx, r.s, r.v, err)
		}
		c.chunks, c.pack = chunks, loc.pack
	}
	var key [64]byte
	hex.Encode(key[:], file.id[:])
	data := c.chunks[string(key[:])]
	if int64(len(data)) != loc.size {
		return failIntegrity(ctx, r.s, r.v, fmt.Errorf("missing chunk %s", key[:]))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := out.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

type leafFD int

func (d leafFD) Write(p []byte) (int, error) {
	for {
		n, err := unix.Write(int(d), p)
		if err != unix.EINTR {
			return max(n, 0), err
		}
	}
}

type leafScratch struct {
	buf        bytes.Buffer
	views      [][]byte
	identities []leafIdentity
	pending    []pendingFile
}

// A wide leaf can monopolize all pack slots. For tiny leaves, copy the
// verified bytes under the exclusive lock, then let the next reader fetch
// its packs while this worker writes and syncs. Never retain pack slices.
func (s *leafScratch) prepare(ctx context.Context, r *blockReader, folder *denseFolder) ([][]byte, error) {
	if folder.bytes > 2<<20 || folder.bytes <= 0 {
		return nil, nil
	}
	var c denseCursor
	buf := &s.buf
	buf.Reset()
	buf.Grow(int(folder.bytes))
	clear(s.views)
	s.views = slices.Grow(s.views[:0], len(folder.files))[:len(folder.files)]
	result := s.views
	for i := range folder.files {
		off := buf.Len()
		if int64(off)+int64(folder.files[i].size) > folder.bytes {
			return nil, errors.New("invalid dense directory size")
		}
		if err := c.write(ctx, r, buf, &folder.files[i]); err != nil {
			return nil, err
		}
		result[i] = buf.Bytes()[off:buf.Len():buf.Len()]
	}
	if int64(buf.Len()) != folder.bytes {
		return nil, errors.New("invalid dense directory size")
	}
	return result, nil
}

func (c *denseCursor) output(ctx context.Context, r *blockReader, w io.Writer, records []denseFile, i int, prepared [][]byte) error {
	if prepared == nil {
		return c.write(ctx, r, w, &records[i])
	}
	if len(prepared) != len(records) || len(prepared[i]) != int(records[i].size) {
		return errors.New("invalid prepared file size")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := w.Write(prepared[i])
	if err == nil && n != len(prepared[i]) {
		return io.ErrShortWrite
	}
	return err
}
