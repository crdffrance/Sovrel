package maint

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"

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
	root     *os.Root
	marker   *os.File
	tag      string
	existing map[string]bool
	resuming bool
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
		restoreNotice(report, "Checking files from the interrupted restore…")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	parents := map[string]bool{".": true}
	var checkDir func(string) error
	checkDir = func(dir string) error {
		if parents[dir] {
			return nil
		}
		if err := checkDir(path.Dir(dir)); err != nil {
			return err
		}
		info, err := root.Lstat(dir)
		if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return fmt.Errorf("destination parent %q is not a real directory", dir)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parents[dir] = true
		return nil
	}
	var required int64
	first := make(map[string]os.FileInfo)
	var scratch []byte
	for _, original := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := outputs[original]
		if err := checkDir(path.Dir(name)); err != nil {
			return nil, err
		}
		info, err := root.Lstat(name)
		exists := err == nil
		if !exists && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if exists && !s.resuming {
			return nil, fmt.Errorf("refusing to overwrite %q", name)
		}
		e := entries[original]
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
				first[canonical] = info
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
					_, err = checkFile(ctx, f, *e, v, c, &scratch, nil, nil)
					f.Close()
					if err != nil {
						return nil, fmt.Errorf("check existing file %q: %w", name, err)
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
	} else {
		restoreNotice(report, fmt.Sprintf("Resuming restore. Verified %d existing entries.", len(s.existing)))
	}
	ok = true
	return s, nil
}

// For a partial file, copy only complete authenticated chunks to a fresh
// private file. Never open a previous partial or a published file for writing.
func checkFile(ctx context.Context, f *os.File, e model.Entry, v *vault.Vault, c *catalog, scratch *[]byte, out *os.File, progress *restoreProgress) (int, error) {
	for i, id := range e.Chunks {
		if err := ctx.Err(); err != nil {
			return i, err
		}
		size := c.chunks[id].size
		if size <= 0 || size > 2<<20 {
			return i, errors.New("invalid restore chunk length")
		}
		if int64(cap(*scratch)) < size {
			*scratch = make([]byte, size)
		}
		b := (*scratch)[:size]
		_, err := io.ReadFull(f, b)
		if out != nil && err == io.EOF {
			return i, nil
		}
		if err != nil {
			return i, err
		}
		if v.ID("chunk", b) != id {
			return i, errors.New("file contents changed since restore")
		}
		if out != nil {
			if _, err := out.Write(b); err != nil {
				return i, err
			}
			progress.wrote(len(b))
		}
	}
	var extra [1]byte
	if _, err := f.Read(extra[:]); err != io.EOF {
		return 0, errors.New("unexpected trailing data in restored file")
	}
	return len(e.Chunks), nil
}

func (s *restoreState) write(ctx context.Context, r *blockReader, out *os.File, tmp, output string, e model.Entry, progress *restoreProgress) error {
	if len(e.Chunks) < 2 {
		return r.writeFile(ctx, out, e, progress)
	}
	part := path.Join(path.Dir(output), ".sovrel-part-"+r.v.ID("local/partial-v1", []byte(s.tag+"\x00"+output)))
	if s.resuming {
		info, err := s.root.Lstat(part)
		if err == nil {
			f, err := openRegular(s.root, part, info)
			if err != nil {
				return err
			}
			var scratch []byte
			n, err := checkFile(ctx, f, e, r.v, r.c, &scratch, out, progress)
			f.Close()
			if err != nil {
				return fmt.Errorf("check interrupted file %q: %w", output, err)
			}
			if err := removeSame(s.root, part, info); err != nil {
				return err
			}
			e.Chunks = e.Chunks[n:]
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	// Save only whole chunks, including when a local write ran out of space.
	start, err := out.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	err = r.writeFile(ctx, out, e, progress)
	if err != nil {
		if st, statErr := out.Stat(); statErr == nil && st.Size() > 0 {
			end := start
			for _, id := range e.Chunks {
				size := r.c.chunks[id].size
				if size > st.Size()-end {
					break
				}
				end += size
			}
			if end == 0 {
				return err
			}
			if end != st.Size() {
				if trimErr := out.Truncate(end); trimErr != nil {
					return errors.Join(err, trimErr)
				}
			}
			if syncErr := out.Sync(); syncErr != nil {
				return errors.Join(err, syncErr)
			}
			if closeErr := out.Close(); closeErr != nil {
				return errors.Join(err, closeErr)
			}
			return errors.Join(err, s.root.Link(tmp, part))
		}
	}
	return err
}

// Keep related small files together, reducing evictions in the verified pack cache.
func groupRestoreFiles(files []restoreFile, c *catalog) {
	if len(files) < 32 {
		return
	}
	buckets := make(map[string][]restoreFile)
	var order []string
	for _, f := range files {
		key := ""
		if len(f.entry.Chunks) > 0 {
			key = c.chunks[f.entry.Chunks[0]].pack
		}
		if _, ok := buckets[key]; !ok {
			order = append(order, key)
		}
		buckets[key] = append(buckets[key], f)
	}
	for _, key := range order {
		files = files[copy(files, buckets[key]):]
	}
}
