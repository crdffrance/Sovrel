package maint

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/vault"
)

const restoreMarker = ".sovrel-restore-v1"

type restoreFile struct {
	name  string
	entry *model.Entry
}

type restoreState struct {
	root        *os.Root
	dense       *denseTree
	marker      *os.File
	tag         string
	existing    map[string]bool
	linkTargets map[string]bool
	resuming    bool
}

func (s *restoreState) close() {
	if s.marker != nil {
		_ = filelock.Unlock(s.marker)
		_ = s.marker.Close()
		s.marker = nil
	}
}
func (s *restoreState) finish() error {
	info, err := s.marker.Stat()
	if err != nil {
		return err
	}
	s.close()
	return removeSame(s.root, restoreMarker, info)
}

func removeSame(root *os.Root, name string, info os.FileInfo) error {
	now, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(info, now) {
		return fmt.Errorf("restore state changed at %q", name)
	}
	return root.Remove(name)
}

// Hard links provide no-replace publication on platforms without atomic
// no-replace rename. Probe the actual destination before reading packs,
// including on resume if there are still files or hard links to publish.
func checkRestorePublication(root *os.Root, link func(string, string) error) (err error) {
	name := ".sovrel-link-test-" + rand.Text()
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("check restore destination %q: %w", root.Name(), err)
	}
	info, statErr := f.Stat()
	closeErr := f.Close()
	if statErr != nil {
		return errors.Join(statErr, closeErr, root.Remove(name))
	}
	defer func() { err = errors.Join(err, removeSame(root, name, info)) }()
	if closeErr != nil {
		return closeErr
	}
	alias := name + ".link"
	if err := link(name, alias); err != nil {
		return fmt.Errorf("cannot safely restore files in %q: choose a writable destination that supports hard links: %w", root.Name(), err)
	}
	return removeSame(root, alias, info)
}

// HasRestoreMarker is only a UI hint. The engine authenticates the marker
// and checks each file independently before reusing any content.
func HasRestoreMarker(dest string) bool {
	st, err := os.Lstat(filepath.Join(dest, restoreMarker))
	return err == nil && st.Mode().IsRegular() && st.Size() == 128
}

func markerTag(destination string, v *vault.Vault, id, selection string) (string, error) {
	dest, err := filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	if selection == "." {
		selection = ""
	}
	return id + v.ID("local/restore-v1", []byte(dest+"\x00"+id+"\x00"+selection)), nil
}

func openRegular(root *os.Root, name string, info os.FileInfo) (*os.File, error) {
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected regular file at %q", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	now, err := f.Stat()
	if err != nil || !os.SameFile(info, now) {
		f.Close()
		return nil, fmt.Errorf("restore file changed at %q", name)
	}
	return f, nil
}

func checkMarker(f *os.File, destination string, v *vault.Vault, selection string) (string, error) {
	b, err := io.ReadAll(io.LimitReader(f, 129))
	if err != nil {
		return "", err
	}
	if len(b) != 128 {
		return "", errors.New("invalid restore marker")
	}
	tag, err := markerTag(destination, v, string(b[:64]), selection)
	if err != nil {
		return "", err
	}
	if !hmac.Equal([]byte(tag), b) {
		return "", errors.New("restore marker does not match this repository, destination or selection")
	}
	return tag, nil
}

// PendingRestore pins "latest" to the original snapshot after an interruption.
func PendingRestore(dest string, v *vault.Vault, selection string) (string, error) {
	if !HasRestoreMarker(dest) {
		return "", nil
	}
	root, err := openRestoreRootWithCreate(dest, false)
	if err != nil {
		return "", err
	}
	defer root.Close()
	st, err := root.Lstat(restoreMarker)
	if err != nil {
		return "", err
	}
	f, err := openRegular(root, restoreMarker, st)
	if err != nil {
		return "", err
	}
	defer f.Close()
	tag, err := checkMarker(f, dest, v, selection)
	if err != nil {
		return "", err
	}
	return tag[:64], nil
}

func prepareRestore(ctx context.Context, root *os.Root, destination string, v *vault.Vault, snap model.Snapshot, selection string, names []string, outputs map[string]string, entries map[string]*model.Entry, c *catalog, report func(RestoreProgress)) (*restoreState, error) {
	return prepareRestorePlan(ctx, root, destination, v, snap, selection, names, outputs, entries, c, report, nil)
}

func prepareRestorePlan(ctx context.Context, root *os.Root, destination string, v *vault.Vault, snap model.Snapshot, selection string, names []string, outputs map[string]string, entries map[string]*model.Entry, c *catalog, report func(RestoreProgress), dense *denseTree) (*restoreState, error) {
	tag, err := markerTag(destination, v, snap.ID, selection)
	if err != nil {
		return nil, err
	}
	s := &restoreState{root: root, tag: tag, existing: make(map[string]bool)}
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	st, err := root.Lstat(restoreMarker)
	if err == nil {
		f, err := openRegular(root, restoreMarker, st)
		if err != nil {
			return nil, err
		}
		if err = filelock.Lock(f); err != nil {
			f.Close()
			return nil, err
		}
		s.marker = f
		got, err := checkMarker(f, destination, v, selection)
		if err != nil {
			return nil, err
		}
		if got != tag {
			return nil, errors.New("an interrupted restore in this directory belongs to another snapshot")
		}
		s.resuming = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	// Resume needs whole entries for authenticated checks of existing files.
	if dense != nil && (s.resuming || outputs != nil) {
		if err := dense.expand(ctx, entries); err != nil {
			return nil, err
		}
		dense = nil
	}
	s.dense = dense
	parents := map[string]bool{".": true}
	var checkDir func(string) error
	checkDir = func(dir string) error {
		if _, seen := parents[dir]; seen {
			return nil
		}
		if err := checkDir(path.Dir(dir)); err != nil {
			return err
		}
		if !parents[path.Dir(dir)] {
			parents[dir] = false
			return nil
		}
		info, err := root.Lstat(dir)
		if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return fmt.Errorf("destination parent %q is not a real directory", dir)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parents[dir] = err == nil
		return nil
	}
	var required int64
	var needsPublication bool
	// Only hard link targets need an identity retained across files.
	if dense == nil {
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if e := entries[name]; e.Kind == "hardlink" {
				if s.linkTargets == nil {
					s.linkTargets = make(map[string]bool)
				}
				s.linkTargets[e.Target] = true
			}
		}
	}
	first := make(map[string]os.FileInfo, len(s.linkTargets))
	var scratch []byte
	var lastCheck time.Time
	var folder *denseFolder
	var offset int
	var regular model.Entry
	regular.Kind = "file"
	for i, original := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.resuming && report != nil && (i == 0 || time.Since(lastCheck) >= 500*time.Millisecond) {
			report(RestoreProgress{Checking: true, Checked: i, ToCheck: len(names)})
			lastCheck = time.Now()
		}
		name := restoreName(outputs, original)
		if err := checkDir(path.Dir(name)); err != nil {
			return nil, err
		}
		// A missing parent makes all of its children absent at preflight.
		// Creation still uses anchored, no-replace operations even if a path appears.
		var info os.FileInfo
		var err error
		if parents[path.Dir(name)] {
			info, err = root.Lstat(name)
		}
		exists := info != nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if exists && !s.resuming {
			return nil, fmt.Errorf("refusing to overwrite %q", name)
		}
		e := entries[original]
		if dense != nil {
			if e != nil {
				folder, offset = dense.folders[original], 0
			} else {
				if folder == nil || offset >= len(folder.files) || folder.names[offset] != original || exists {
					return nil, errors.New("inconsistent restore group")
				}
				regular.Size = int64(folder.files[offset].size)
				offset++
				e = &regular
			}
		}
		switch e.Kind {
		case "dir":
			if exists && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
				return nil, fmt.Errorf("unexpected directory type at %q", name)
			}
		case "symlink":
			if exists {
				target, err := root.Readlink(name)
				if err != nil || filepath.ToSlash(target) != restoredLinkTarget(original, e.Target, outputs) {
					return nil, fmt.Errorf("link changed at %q", name)
				}
			}
		case "file", "hardlink":
			needsPublication = needsPublication || !exists
			canonical := original
			if e.Kind == "hardlink" {
				canonical = e.Target
				e = entries[canonical]
			}
			if other, seen := first[canonical]; seen {
				if exists && (other == nil || !os.SameFile(info, other)) {
					return nil, fmt.Errorf("hard link changed at %q", name)
				}
			} else {
				if s.linkTargets[canonical] {
					first[canonical] = info
				}
				if !exists {
					// Include allocation slack for a typical 4 KiB filesystem.
					if e.Size > math.MaxInt64-4095 {
						return nil, errors.New("restore size overflow")
					}
					allocation := (e.Size + 4095) &^ 4095
					if allocation > math.MaxInt64-required {
						return nil, errors.New("restore size overflow")
					}
					required += allocation
				} else {
					if info.Size() != e.Size {
						return nil, fmt.Errorf("restored file size changed at %q", name)
					}
					f, err := openRegular(root, name, info)
					if err != nil {
						return nil, err
					}
					_, err = checkFile(ctx, f, *e, v, c, &scratch, nil)
					f.Close()
					if err != nil {
						return nil, fmt.Errorf("check existing file %q: %w", name, err)
					}
					// A crash after no-replace publication can leave a second
					// name for the same verified file. Never unlink a different file.
					for _, temp := range s.partialNames(v, name) {
						st, err := root.Lstat(temp)
						if errors.Is(err, os.ErrNotExist) {
							continue
						}
						if err != nil {
							return nil, err
						}
						if !os.SameFile(info, st) {
							return nil, fmt.Errorf("unexpected restore file at %q", temp)
						}
						if err := removeSame(root, temp, info); err != nil {
							return nil, err
						}
					}
				}
			}
		}
		if exists {
			s.existing[name] = true
		}
	}
	if err := space.Check(root.Name(), uint64(required)+4096); err != nil {
		return nil, err
	}
	if needsPublication {
		if err := checkRestorePublication(root, root.Link); err != nil {
			return nil, err
		}
	}
	if !s.resuming {
		f, err := root.OpenFile(restoreMarker, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		s.marker = f
		if err = filelock.Lock(f); err == nil {
			if _, err = f.WriteString(tag); err == nil {
				err = f.Sync()
			}
		}
		if err != nil {
			_ = s.finish()
			return nil, err
		}
	} else if report != nil {
		report(RestoreProgress{Checking: true, Checked: len(names), ToCheck: len(names)})
	}
	ok = true
	return s, nil
}

type partialCopy struct {
	reader   *blockReader
	out      io.Writer
	progress *restoreProgress
}

// For a partial file, copy only complete authenticated chunks to a fresh
// private file. Never open a previous partial or a published file for writing.
func checkFile(ctx context.Context, f *os.File, e model.Entry, v *vault.Vault, c *catalog, scratch *[]byte, partial *partialCopy) (int, error) {
	for i, id := range e.Chunks {
		if err := ctx.Err(); err != nil {
			return i, err
		}
		size := c.at(id).size
		if size <= 0 || size > 2<<20 {
			return i, errors.New("invalid restore chunk length")
		}
		if int64(cap(*scratch)) < size {
			*scratch = make([]byte, size)
		}
		b := (*scratch)[:size]
		n, err := io.ReadFull(f, b)
		if partial != nil && err == io.ErrUnexpectedEOF {
			// A crash can split a write. Check the surviving bytes too, then
			// copy the whole authenticated chunk, never the incomplete tail.
			chunks, readErr := partial.reader.readPack(ctx, c.at(id).pack)
			if readErr != nil {
				return i, failIntegrity(ctx, partial.reader.s, v, readErr)
			}
			data := chunks[id]
			if len(data) != len(b) || !hmac.Equal(data[:n], b[:n]) {
				return i, errors.New("partial file contents changed since restore")
			}
			b, err = data, nil
		}
		if partial != nil && err == io.EOF {
			return i, nil
		}
		if err != nil {
			return i, err
		}
		if v.ID("chunk", b) != id {
			return i, errors.New("file contents changed since restore")
		}
		if partial != nil {
			if _, err := partial.out.Write(b); err != nil {
				return i, err
			}
			if partial.progress != nil {
				partial.progress.wrote(len(b))
			}
		}
	}
	var extra [1]byte
	if _, err := f.Read(extra[:]); err != io.EOF {
		return 0, errors.New("unexpected trailing data in restored file")
	}
	return len(e.Chunks), nil
}

// Use two authenticated names per output. A process killed during a copy may
// leave both. Never append to an existing file or search by wildcard.
func (s *restoreState) partialNames(v *vault.Vault, output string) [2]string {
	base := path.Join(path.Dir(output), ".sovrel-part-"+v.ID("local/partial-v1", []byte(s.tag+"\x00"+output)))
	return [2]string{base, base + ".next"}
}

type restoreStage struct {
	name     string
	previous string
	info     os.FileInfo
	keep     bool
}

func (s *restoreState) stage(ctx context.Context, r *blockReader, output string, e model.Entry) (*restoreStage, error) {
	names := s.partialNames(r.v, output)
	stage := &restoreStage{name: names[0]}
	if !s.resuming {
		return stage, nil
	}
	for i, name := range names {
		info, err := s.root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > e.Size {
			return nil, fmt.Errorf("unexpected interrupted file at %q", name)
		}
		if stage.info == nil {
			stage.previous, stage.info, stage.name = name, info, names[1-i]
			continue
		}
		// During a second interruption, the shorter copy is redundant.
		// Authenticate it before removing it to free the next output slot.
		if info.Size() > stage.info.Size() {
			stage.name = stage.previous
			stage.previous = name
			stage.info, info = info, stage.info
		}
		if _, err := s.copyPartial(ctx, r, stage.name, info, e, io.Discard, nil); err != nil {
			return nil, err
		}
	}
	return stage, nil
}

func (s *restoreState) copyPartial(ctx context.Context, r *blockReader, name string, info os.FileInfo, e model.Entry, out io.Writer, progress *restoreProgress) (int, error) {
	f, err := openRegular(s.root, name, info)
	if err != nil {
		return 0, err
	}
	var scratch []byte
	n, err := checkFile(ctx, f, e, r.v, r.c, &scratch, &partialCopy{reader: r, out: out, progress: progress})
	if err = errors.Join(err, f.Close()); err != nil {
		return 0, err
	}
	if file, ok := out.(interface{ Sync() error }); ok {
		if err := file.Sync(); err != nil {
			return 0, err
		}
	}
	return n, removeSame(s.root, name, info)
}

type restoreOutput interface {
	io.Writer
	Stat() (os.FileInfo, error)
	Sync() error
}

func (s *restoreState) write(ctx context.Context, r *blockReader, out restoreOutput, stage *restoreStage, output string, e model.Entry, progress *restoreProgress) error {
	if stage.info != nil {
		n, err := s.copyPartial(ctx, r, stage.previous, stage.info, e, out, progress)
		if err != nil {
			return fmt.Errorf("check interrupted file %q: %w", output, err)
		}
		e.Chunks = e.Chunks[n:]
	}
	err := r.writeFile(ctx, out, e, progress)
	if err == nil {
		return nil
	}
	// A short final write is checked against the authenticated pack on retry.
	// Keep the new partial even if the device failed to flush it.
	info, statErr := out.Stat()
	if statErr != nil || info.Size() > 0 {
		stage.keep = true
		return errors.Join(err, statErr, out.Sync())
	}
	return err
}

// Keep related small files together, reducing evictions in the verified pack cache.
func groupRestoreFiles(ctx context.Context, files []restoreFile, c *catalog) error {
	if len(files) < 32 || uint64(len(files)) > math.MaxUint32 {
		return ctx.Err()
	}
	pack := func(f restoreFile) string {
		if len(f.entry.Chunks) == 0 {
			return ""
		}
		return c.at(f.entry.Chunks[0]).pack
	}
	// A normal first backup is already in pack order. Avoid a second
	// file-sized array unless incremental changes interleave packs.
	positions := make(map[string]int)
	var order []string
	var previous string
	interleaved := false
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := pack(f)
		if positions[key] == 0 {
			order = append(order, key)
		} else if key != "" && previous != key {
			interleaved = true
		}
		positions[key]++
		if key != "" {
			previous = key
		}
	}
	if !interleaved {
		return nil
	}
	start := 0
	for _, key := range order {
		n := positions[key]
		positions[key] = start
		start += n
	}
	// Permute in place. Four bytes per file replace a second array of
	// names and pointers. Keep the original order within each pack.
	dest := make([]uint32, len(files))
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := pack(f)
		dest[i] = uint32(positions[key])
		positions[key]++
	}
	for i := range files {
		for int(dest[i]) != i {
			if err := ctx.Err(); err != nil {
				return err
			}
			j := dest[i]
			files[i], files[j] = files[j], files[i]
			dest[i], dest[j] = dest[j], dest[i]
		}
	}
	return ctx.Err()
}
