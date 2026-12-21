//go:build !windows

package maint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sync"

	"golang.org/x/sys/unix"
)

var errNamedStage = errors.New("use named restore staging")

// Bound descriptors independently of snapshot size. The parent budget
// lets sparse runs from incremental packs share one sync submission.
const syncWindow = 256
const minSyncGroup = 32
const maxSyncParents = 32

// A medium-sized file interleaved every few entries must not push the
// entire tree onto the serial fsync path. Keep the same per-writer byte
// budget and preserve named staging for larger files and partial copies.
const anonymousLimit = 64 << 10
const syncBytes = syncWindow * anonymousLimit
const maxSyncFile = syncBytes / minSyncGroup

type fileSyncer interface {
	// Return the number of submitted files. A successful return guarantees
	// that each file in that prefix has completed its own full fsync.
	sync([]pendingFile) (int, error)
	close() error
}

func syncGroup(files []restoreFile) int {
	var previous string
	var parents int
	var bytes int64
	for i, f := range files[:min(len(files), syncWindow)] {
		if f.entry.Size > maxSyncFile || len(f.entry.Chunks) > 1 || f.entry.Size > syncBytes-bytes {
			return max(1, i)
		}
		bytes += f.entry.Size
		if dir := path.Dir(f.name); dir != previous {
			if parents == maxSyncParents {
				return i
			}
			parents++
			previous = dir
		}
	}
	return min(len(files), syncWindow)
}

func (r *blockReader) publishUnix(ctx context.Context, root *os.Root, files []restoreFile, state *restoreState, progress *restoreProgress) (result error) {
	normal := func(items []restoreFile) error {
		return r.publishFiles(ctx, items, state.resuming, progress, func(ctx context.Context, task restoreFile) error {
			return r.restoreOne(ctx, root, task, progress, state)
		})
	}
	if len(files) < 2*syncWindow || r.workers < 2 || !supportsSyncGroups(state) {
		return normal(files)
	}
	var writers []batchWriter
	defer func() {
		if len(writers) == 0 {
			return
		}
		var closing sync.WaitGroup
		errs := make([]error, len(writers))
		for i, w := range writers {
			closing.Go(func() { errs[i] = w.queue.close() })
		}
		closing.Wait()
		for _, err := range errs {
			if err != nil {
				result = errors.Join(result, err)
			}
		}
	}()
	for len(files) > 0 {
		// Split into runs of small sibling groups and ordinary files. The
		// fallback keeps its own concurrent publisher for irregular trees.
		start := 0
		for start < len(files) {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := syncGroup(files[start:])
			if n >= minSyncGroup {
				break
			}
			start += n
		}
		if start > 0 {
			if err := normal(files[:start]); err != nil {
				return err
			}
			files = files[start:]
			if len(files) == 0 {
				return nil
			}
		}
		if writers == nil {
			// One worker can prepare the next group while the other waits
			// for its syncs. Never exceed two groups or the download limit.
			for range 2 {
				q := newFileSync(syncWindow)
				if q == nil {
					break
				}
				writers = append(writers, batchWriter{q, make([]pendingFile, syncWindow)})
			}
			if len(writers) == 0 {
				return normal(files)
			}
		}
		var lock sync.Mutex
		var group sync.WaitGroup
		run, cancel := context.WithCancelCause(ctx)
		var previous string
		warm := make(chan struct{}, 1)
		for _, w := range writers {
			group.Go(func() {
				for run.Err() == nil {
					lock.Lock()
					if len(files) == 0 {
						lock.Unlock()
						return
					}
					n := syncGroup(files)
					if n < minSyncGroup {
						lock.Unlock()
						return
					}
					// Both writers often need the same pack for thousands of
					// files. Use the other download slot for the next run.
					if next := r.nextSmallPack(files, &previous); next != "" {
						select {
						case warm <- struct{}{}:
							group.Go(func() {
								defer func() { <-warm }()
								if _, err := r.readPack(run, next); err != nil && run.Err() == nil {
									cancel(failIntegrity(run, r.s, r.v, err))
								}
							})
						default:
						}
					}
					items := files[:n]
					files = files[n:]
					lock.Unlock()
					done, err := r.publishGroup(run, root, items, state, progress, w.pending[:n], w.queue)
					if err != nil {
						cancel(fmt.Errorf("restore group starting at %s: %w", items[0].name, err))
						return
					}
					for _, task := range items[done:] {
						if run.Err() != nil {
							return
						}
						if err := r.restoreOne(run, root, task, progress, state); err != nil {
							cancel(err)
							return
						}
						progress.fileDone()
					}
				}
			})
		}
		group.Wait()
		err := context.Cause(run)
		cancel(nil)
		if err != nil {
			return err
		}
	}
	return nil
}

type batchWriter struct {
	queue   fileSyncer
	pending []pendingFile
}

func (r *blockReader) publishGroup(ctx context.Context, root *os.Root, files []restoreFile, state *restoreState, progress *restoreProgress, pending []pendingFile, queue fileSyncer) (done int, result error) {
	if len(files) == 0 || len(files) > syncWindow || len(files) != len(pending) {
		return 0, errors.New("invalid restore group size")
	}
	// Pin every run's actual parent for creation, publication and cleanup.
	// Never look it up by path when removing an unpublished staging file.
	var parents [syncWindow]*os.File
	var last string
	defer func() {
		for i := range pending {
			if pending[i].out != nil {
				result = errors.Join(result, pending[i].finish(parents[i], false))
			}
			if parents[i] != nil && (i == len(pending)-1 || parents[i+1] != parents[i]) {
				if err := parents[i].Close(); err != nil {
					result = errors.Join(result, err)
				}
			}
		}
	}()
	var err error
	for i, task := range files {
		dir := path.Dir(task.name)
		if i == 0 || dir != last {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			parents[i], err = anchor(root, dir, false)
			if errors.Is(err, unix.EMFILE) || errors.Is(err, unix.ENFILE) {
				return 0, nil
			}
			if err != nil {
				return 0, err
			}
			last = dir
		} else {
			parents[i] = parents[i-1]
		}
	}
	_, canAnonymous := queue.(interface{ supportsUnnamedFiles() })
	// Charge progress at publication. A fallback can restage part of a group.
	var silent restoreProgress
	anonymous := canAnonymous && !r.namedOnly.Load()
	for i, task := range files {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		parent := parents[i]
		unnamed := anonymous && task.entry.Size <= anonymousLimit
		if unnamed && state.resuming {
			// Probe both authenticated names, including the second slot
			// from a previous interruption. Any existing entry or lookup
			// error goes through the full named resume checks.
			for _, name := range state.partialNames(r.v, task.name) {
				var st unix.Stat_t
				if unix.Fstatat(int(parent.Fd()), path.Base(name), &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT {
					unnamed = false
					break
				}
			}
		}
		if unnamed {
			pending[i], err = r.stageAnonymous(ctx, parent, task)
			if err == errNamedStage {
				r.namedOnly.Store(true)
				if i != 0 || pending[i].out != nil {
					return 0, nil
				}
				anonymous, unnamed = false, false
			}
		}
		if !unnamed {
			pending[i], err = r.stageFile(ctx, parent, task, &silent, state)
		}
		if err != nil {
			if pending[i].out == nil && (errors.Is(err, unix.EMFILE) || errors.Is(err, unix.ENFILE)) {
				// Close the unpublished group before retrying one file
				// at a time. Even reopening the parent can require an FD.
				return 0, nil
			}
			return 0, fmt.Errorf("stage %s: %w", task.name, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	submitted, err := queue.sync(pending)
	if err != nil {
		return 0, err
	}
	for i := submitted; i < len(pending); i++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if err := pending[i].out.Sync(); err != nil {
			return 0, fmt.Errorf("sync %s: %w", files[i].name, err)
		}
	}
	// No symlink traversal or publication into a replaced parent after the wait.
	for i, parent := range parents[:len(files)] {
		if i > 0 && parent == parents[i-1] {
			continue
		}
		dir := path.Dir(files[i].name)
		if dir == "." {
			continue
		}
		current, err := anchor(root, dir, false)
		if errors.Is(err, unix.EMFILE) || errors.Is(err, unix.ENFILE) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		now, err := current.Stat()
		current.Close()
		if err != nil {
			return 0, err
		}
		original, err := parent.Stat()
		if err != nil {
			return 0, err
		}
		if !os.SameFile(original, now) {
			return 0, errors.New("restore parent changed")
		}
	}
	for i := range pending {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		if err := pending[i].finish(parents[i], true); err != nil {
			if err == errNamedStage {
				r.namedOnly.Store(true)
				return done, nil
			}
			return done, fmt.Errorf("publish %s: %w", files[i].name, err)
		}
		done++
		progress.wrote(int(files[i].entry.Size))
		progress.fileDone()
	}
	return done, nil
}

// Called under the work distributor lock. Look only within verified,
// single-chunk file groups. Bound the lookahead even for duplicate content.
func (r *blockReader) nextSmallPack(files []restoreFile, previous *string) string {
	for i, task := range files[:min(16384, len(files))] {
		if len(task.entry.Chunks) != 1 || task.entry.Size > maxSyncFile {
			return ""
		}
		key := r.c.chunks[task.entry.Chunks[0]].pack
		if i == 0 {
			if key == *previous {
				return ""
			}
			*previous = key
		} else if key != *previous {
			if i >= minSyncGroup && r.collected[key] == nil {
				return key
			}
			return ""
		}
	}
	return ""
}
