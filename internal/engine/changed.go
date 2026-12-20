package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/model"
)

// Only a previously observed regular file can be a transient omission.
// A missing source root or directory must still raise an alert.
var errFileVanished = errors.New("source file disappeared during backup")

func fileReadIssue(err error) error {
	var src sourceIOError
	if errors.As(err, &src) && errors.Is(src, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", errFileVanished, err)
	}
	return err
}

// Keep only selected relative names, never file handles or data. Bound the
// backlog even if the whole source is being rewritten. Overflow follows
// the normal partial-backup path, with an explicit omission for each file.
type changedFiles struct {
	names []string
	cost  int
}

func (q *changedFiles) deferRead(rel string, err error) bool {
	var sourceErr sourceIOError
	if !errors.Is(err, errSourceChanged) && !(errors.As(err, &sourceErr) && errors.Is(sourceErr, fs.ErrNotExist)) {
		return false
	}
	cost := len(rel) + 32
	if cost > (8<<20)-q.cost {
		return false
	}
	q.names = append(q.names, rel)
	q.cost += cost
	return true
}

// Retry once, before the root handle is closed and the final root and
// marker checks run. A single quiet period covers the whole batch.
func (w *walker) retryFiles(ctx context.Context, root *os.Root, r model.Root, real string, q changedFiles) error {
	if len(q.names) == 0 {
		return nil
	}
	if w.info != nil {
		w.info(fmt.Sprintf("Retrying changed files in %q (%d queued).", r.Name, len(q.names)))
	}
	// A writer can still be active long after the first failed read.
	// Allow a short settling interval at the end of the scan, once per root.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(200 * time.Millisecond):
	}
	// Preserve the original protected identities and also reject new hard
	// links to secrets that have been replaced since the first pass.
	fresh, err := protect(w.protected.names)
	if err != nil {
		return err
	}
	recovered := 0
	for _, rel := range q.names {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := path.Join(r.Name, rel)
		err := w.retryFile(ctx, root, r, real, rel, name, fresh)
		if err == nil {
			recovered++
			continue
		}
		if !w.skipSourceIssue(name, fileReadIssue(err)) {
			return err
		}
	}
	if w.info != nil {
		w.info(fmt.Sprintf("Recovered %d of %d files on retry in %q.", recovered, len(q.names), r.Name))
	}
	return nil
}

func (w *walker) retryFile(ctx context.Context, root *os.Root, r model.Root, real, rel, name string, fresh protectedPaths) error {
	// A formerly ordinary directory may now be a link into an excluded
	// subtree. Check every component, including Windows junctions.
	if r.CheckSource != nil {
		st, e := root.Stat(".")
		if e != nil {
			return sourceFilesystemError(e)
		}
		if !r.CheckSource(real, st) {
			return sourceFilesystemError(errors.New("delegated root changed"))
		}
	}
	var part string
	for component := range strings.SplitSeq(rel, "/") {
		part = path.Join(part, component)
		st, err := retrySourceLock(ctx, func() (os.FileInfo, error) { return root.Lstat(part) })
		if err != nil {
			return sourceFilesystemError(err)
		}
		abs := filepath.Join(real, filepath.FromSlash(part))
		if r.CheckSource != nil && !r.CheckSource(abs, st) {
			return sourceFilesystemError(errors.New("delegated source boundary changed"))
		}
		if w.protected.contains(abs, st) || fresh.contains(abs, st) {
			return sourceFilesystemError(errors.New("replacement is protected"))
		}
		typ, err := sourceReparseType(real, part, st)
		if err != nil {
			return sourceFilesystemError(err)
		}
		if typ != ordinarySource || st.Mode()&fs.ModeSymlink != 0 {
			return errSourceChanged
		}
		if part != rel {
			if !st.IsDir() {
				return errSourceChanged
			}
			continue
		}
		if !st.Mode().IsRegular() {
			return errSourceChanged
		}
		entry := sourceEntry(name, st)
		entry.Kind = "file"
		entry.Size = st.Size()
		return w.emit(sourceItem{Entry: entry, Info: st, Root: root, Rel: rel, Abs: abs, Cautious: true})
	}
	return errSourceChanged
}
