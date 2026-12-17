package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"sovrel.local/sovrel/internal/model"
)

// One ordinary v1 snapshot contains an independently recoverable chain.
// Mandatory files may never be skipped, even when partial file jobs are allowed.
func (b *writer) archiveDatabase() error {
	if len(b.opt.Archive) < 2 || len(b.opt.ArchiveIndex) == 0 {
		return errors.New("empty SQL recovery set")
	}
	guard, err := protect(append(append([]string{}, b.opt.ExcludePaths...), b.opt.CacheDir))
	if err != nil {
		return err
	}
	for _, f := range b.opt.Archive {
		if err := b.ctx.Err(); err != nil {
			return err
		}
		if err := b.archiveMember(f, guard); err != nil {
			return fmt.Errorf("archive %s: %w", f.Name, err)
		}
	}
	chunks, size, err := b.read(bytes.NewReader(b.opt.ArchiveIndex), int64(len(b.opt.ArchiveIndex)))
	if err != nil {
		return err
	}
	b.snap.Entries = append(b.snap.Entries, model.Entry{Path: "replay.json", Kind: "file", Size: size, Chunks: chunks, Mtime: b.snap.Created, Mode: 0600})
	b.stats.Files++
	return nil
}

func (b *writer) archiveMember(f model.ArchiveFile, guard protectedPaths) error {
	dir, base := filepath.Split(f.Path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	st, err := root.Lstat(base)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(f.Path)
	if err != nil {
		return err
	}
	if guard.contains(f.Path, st) || guard.contains(resolved, st) {
		return errors.New("protected archive input")
	}
	if !st.Mode().IsRegular() || st.Size() != f.Size || !st.ModTime().Equal(f.ModTime) || f.Validate == nil {
		return errors.New("archive input changed")
	}
	item := sourceItem{Info: st, Root: root, Rel: base, Abs: f.Path, Archive: &f, Entry: model.Entry{Path: f.Name, Kind: "file", Size: st.Size(), Mtime: st.ModTime(), Mode: 0600}}
	// Bypass hard-link coalescing for independently validated archive members.
	e, err := b.regular(item)
	if err != nil {
		return err
	}
	if e.Kind != "file" {
		return errors.New("archive members must be independent files")
	}
	b.stats.Files++
	b.snap.Entries = append(b.snap.Entries, e)
	if b.opt.StreamManifest && len(b.snap.Entries) >= entriesPerPage {
		return b.writePage()
	}
	return nil
}

// Feed exactly the bytes being chunked to the CRC validator. Closing either
// end unblocks the other even on early validation or repository errors.
// Never save the cache stamp or publish the snapshot until both succeed.
func (b *writer) readValidatedLog(src io.Reader, member model.ArchiveFile) ([]string, int64, error) {
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := member.ValidateStream(b.ctx, r)
		r.CloseWithError(err)
		done <- err
	}()
	ids, n, err := b.read(io.TeeReader(src, w), member.Size)
	w.CloseWithError(err)
	if validation := <-done; validation != nil {
		return nil, n, errors.Join(validation, err)
	}
	return ids, n, err
}
