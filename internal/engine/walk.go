package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
)

type rules struct{ includes, excludes []string }

const (
	codexMaintenanceLock     = "temporary Codex SQLite maintenance lock"
	windowsDirectoryJunction = "Windows directory junction or mounted volume"
	systemSpecialEntry       = "runtime socket, pipe or device"
)

// ErrUnsupportedSourceType identifies an entry the snapshot format cannot store.
var ErrUnsupportedSourceType = errors.New("unsupported special file")

type sourceReparse uint8

const (
	ordinarySource sourceReparse = iota
	junctionSource
	cloudSource
	offlineCloudSource
)

func validatePatterns(patterns []string) error {
	for _, p := range patterns {
		if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) || !doublestar.ValidatePattern(p) {
			return fmt.Errorf("invalid relative pattern %q", p)
		}
		for _, c := range strings.Split(p, "/") {
			if c == ".." || c == "." || c == "" {
				return fmt.Errorf("invalid relative pattern %q", p)
			}
		}
	}
	return nil
}

// A matching directory applies its policy to its whole subtree.
func matches(patterns []string, name string) bool {
	if len(patterns) == 0 {
		return false
	}
	for name != "." {
		for _, p := range patterns {
			ok, _ := doublestar.Match(p, name)
			if ok {
				return true
			}
		}
		name = path.Dir(name)
	}
	return false
}
func (r rules) mayDescend(dir string) bool {
	if dir == "." || len(r.includes) == 0 || matches(r.includes, dir) {
		return true
	}
	for _, p := range r.includes {
		prefix := ""
		for _, seg := range strings.Split(p, "/") {
			if strings.ContainsAny(seg, "*?[{") {
				break
			}
			prefix = path.Join(prefix, seg)
		}
		if prefix == "" || prefix == dir || strings.HasPrefix(prefix, dir+"/") || strings.HasPrefix(dir, prefix+"/") {
			return true
		}
	}
	return false
}

type protectedPaths struct {
	names []string
	files []os.FileInfo
}

func protect(paths []string) (protectedPaths, error) {
	var p protectedPaths
	for _, item := range paths {
		if item == "" {
			continue
		}
		abs, e := filepath.Abs(item)
		if e != nil {
			return p, e
		}
		p.names = append(p.names, abs)
		other, e := filepath.EvalSymlinks(abs)
		if e != nil {
			// The backup account may not be able to traverse an excluded
			// directory (for example, an offline kit under /root). Its path
			// still needs to be excluded from any source it can walk.
			if errors.Is(e, fs.ErrNotExist) || errors.Is(e, fs.ErrPermission) {
				continue
			}
			return p, e
		}
		if abs != other {
			p.names = append(p.names, other)
		}
		info, e := os.Stat(abs)
		if e != nil {
			if errors.Is(e, fs.ErrNotExist) || errors.Is(e, fs.ErrPermission) {
				continue
			}
			return p, e
		}
		p.files = append(p.files, info)
	}
	return p, nil
}
func (p protectedPaths) contains(name string, info os.FileInfo) bool {
	for _, n := range p.names {
		if name == n || len(name) > len(n) && name[len(n)] == filepath.Separator && strings.HasPrefix(name, n) {
			return true
		}
	}
	return info != nil && p.sameFile(info)
}

func (p protectedPaths) sameFile(info os.FileInfo) bool {
	for _, f := range p.files {
		if os.SameFile(f, info) {
			return true
		}
	}
	return false
}

type sourceItem struct {
	anchor   *sourceAnchor
	cacheKey string // Derived from the logical path by the small-file batch.
	Archive  *model.ArchiveFile
	Entry    model.Entry
	Info     os.FileInfo
	Root     *os.Root
	Rel      string
	Abs      string
	Cautious bool
	Frozen   bool
	Cloud    bool
}

func sourceEntry(name string, info os.FileInfo) model.Entry {
	uid, gid := sourceOwner(info)
	return model.Entry{Path: name, Mode: uint32(info.Mode()), Mtime: info.ModTime().UTC(), UID: uid, GID: gid}
}

type walker struct {
	countOnly        func(bool) error // display estimate only, never on a backup or preview
	pipeline         bool
	filterBeforeSort bool
	retryChanged     bool
	info             func(string)
	batch            func([]sourceItem, func(sourceItem, error) error) error
	protected        protectedPaths
	emit             func(sourceItem) error
	note             func(name, reason string) error
	skipLocked       func(name string)
	skipUnavailable  func(name string, reason error)
	dirs             []sourceItem
}

// WalkDir reports directory listing failures after it visits the directory.
// Retry a share or file lock there just as we do when opening file contents.
type sourceDirectoryFS struct {
	fs.FS
	ctx          context.Context
	includes     []string
	exact        map[string]struct{}
	parallelStat bool
	countOnly    bool
}

func (s sourceDirectoryFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return retrySourceLock(s.ctx, func() ([]fs.DirEntry, error) {
		if len(s.includes) == 0 || matches(s.includes, name) {
			return fs.ReadDir(s.FS, name)
		}
		return s.selectedFiles(name)
	})
}

// ReadDir already handles whole subtrees when their parent matches.
// For a long list of literal paths, test the remaining regular files by
// their full relative name. Keep the glob matcher for ambiguous patterns.
// The walker rechecks every retained entry, including excluded paths.
func literalSelections(includes []string) map[string]struct{} {
	if len(includes) < 8 {
		return nil
	}
	for _, p := range includes {
		if strings.ContainsAny(p, "*?[]{}\\") || strings.ContainsRune(p, utf8.RuneError) || !fs.ValidPath(p) || p == "." {
			return nil
		}
	}
	names := make(map[string]struct{}, len(includes))
	for _, p := range includes {
		names[p] = struct{}{}
	}
	return names
}

func (s sourceDirectoryFS) selected(rel string) bool {
	if s.exact != nil {
		_, ok := s.exact[rel]
		return ok
	}
	return matches(s.includes, rel)
}

// A narrow include can select a few hundred files from a very large directory.
// Only retain and sort the selected regular files. Keep directories, special
// entries and Windows lock diagnostics on the ordinary walker path. The
// original path, identity, selection and permission checks still run there.
func (s sourceDirectoryFS) selectedFiles(name string) ([]fs.DirEntry, error) {
	f, err := s.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dir, ok := f.(fs.ReadDirFile)
	if !ok {
		return fs.ReadDir(s.FS, name)
	}
	var selected []fs.DirEntry
	for {
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := dir.ReadDir(1024)
		for _, d := range batch {
			rel := d.Name()
			if name != "." {
				rel = name + "/" + rel
			}
			if !d.Type().IsRegular() || (runtime.GOOS == "windows" && strings.EqualFold(d.Name(), ".sqlite-maintenance.lock")) || s.selected(rel) {
				selected = append(selected, d)
			}
		}
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			slices.SortFunc(selected, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
			return selected, err
		}
	}
}

// unavailableRoot is reported when the contents of a source cannot be listed.
type unavailableRoot struct{ error }

func (e unavailableRoot) Unwrap() error { return e.error }

func (w *walker) walk(ctx context.Context, r model.Root) error {
	if !filepath.IsAbs(r.Path) || !fs.ValidPath(r.Name) || r.Name == "." || strings.Contains(r.Name, "/") {
		return fmt.Errorf("invalid root %q", r.Name)
	}
	rule := rules{r.Include, r.Exclude}
	if e := validatePatterns(rule.includes); e != nil {
		return e
	}
	if e := validatePatterns(rule.excludes); e != nil {
		return e
	}
	real := filepath.Clean(r.Path)
	logical := real
	var e error
	if r.OriginalPath == "" {
		real, e = retrySourceLock(ctx, func() (string, error) { return filepath.EvalSymlinks(r.Path) })
		logical = real
	} else {
		if !filepath.IsAbs(r.OriginalPath) {
			return fmt.Errorf("invalid original path for %s", r.Name)
		}
		logical = filepath.Clean(r.OriginalPath)
	}
	if e != nil {
		return unavailableRoot{fmt.Errorf("%s: %w", r.Name, e)}
	}
	if r.CheckSource != nil && real != filepath.Clean(r.Path) {
		return fmt.Errorf("delegated source redirected")
	}
	root, e := retrySourceLock(ctx, func() (*os.Root, error) { return os.OpenRoot(real) })
	if e != nil {
		return unavailableRoot{fmt.Errorf("open source %s: %w", r.Name, e)}
	}
	defer root.Close()
	start, e := retrySourceLock(ctx, func() (os.FileInfo, error) { return root.Stat(".") })
	if e != nil {
		return unavailableRoot{fmt.Errorf("inspect source %s: %w", r.Name, e)}
	}
	if r.CheckSource != nil && !r.CheckSource(logical, start) {
		return fmt.Errorf("delegated root changed")
	}
	if w.protected.contains(logical, start) {
		return fmt.Errorf("root %s is reserved for local secrets or cache", r.Name)
	}
	var marker os.FileInfo
	if r.Marker != "" {
		if !fs.ValidPath(r.Marker) || r.Marker == "." {
			return fmt.Errorf("invalid marker in %s", r.Name)
		}
		marker, e = root.Lstat(r.Marker)
		if e != nil {
			return unavailableRoot{fmt.Errorf("source %s marker %s: %w", r.Name, r.Marker, e)}
		}
		if !marker.Mode().IsRegular() {
			return fmt.Errorf("marker must be a regular file: %s", r.Marker)
		}
	}
	var anchor *sourceAnchor
	if w.batch != nil && !r.Cautious && r.CheckSource == nil {
		anchor = pinSource(root)
		defer anchor.close()
	}
	var changed changedFiles
	w.dirs = nil
	// Only selected, fully checked items reach the read workers. Consume the
	// batch before a directory boundary, retry pass or closing the root.
	handle := func(item sourceItem, err error) error {
		if err != nil && w.retryChanged && item.Entry.Kind == "file" && !item.Frozen && !item.Cloud && changed.deferRead(item.Rel, err) {
			return nil
		}
		if item.Entry.Kind == "file" && w.skipSourceIssue(item.Entry.Path, fileReadIssue(err)) {
			return nil
		}
		return err
	}
	// One batch owns the writer while the walker collects metadata for
	// the next. Join at every writer callback and on every exit so the
	// source handle, retries and snapshot order have a single owner.
	var batch, spare []sourceItem
	var batchBytes int64
	var pending chan error
	waitBatch := func() error {
		if pending == nil {
			return nil
		}
		err := <-pending
		pending = nil
		clear(spare)
		spare = spare[:0]
		return err
	}
	flush := func() error {
		if err := waitBatch(); err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		batchBytes = 0
		err := w.batch(batch, handle)
		clear(batch)
		batch = batch[:0]
		return err
	}
	dispatch := func() error {
		if w.pipeline && r.CheckSource == nil {
			if err := waitBatch(); err != nil {
				return err
			}
			batchBytes = 0
			batch, spare = spare, batch
			pending = make(chan error, 1)
			go func(items []sourceItem, done chan<- error) {
				done <- w.batch(items, handle)
			}(spare, pending)
			return nil
		}
		return flush()
	}
	directory := sourceDirectoryFS{FS: root.FS(), ctx: ctx, countOnly: w.countOnly != nil,
		parallelStat: w.pipeline && !r.Cautious && r.CheckSource == nil && runtime.GOMAXPROCS(0) > 1}
	if w.filterBeforeSort {
		// Previews and estimates need a record of every exclusion.
		directory.includes = rule.includes
		directory.exact = literalSelections(rule.includes)
	}
	namePrefix := r.Name + "/"
	absPrefix := strings.TrimSuffix(logical, string(filepath.Separator)) + string(filepath.Separator)
	e = directory.walk(root, start, func(rel string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		name, abs := r.Name, logical
		if rel != "." {
			// Paths come directly from the rooted listing in slash-separated
			// form. Neither base is relative and no entry is "." or "..".
			name = namePrefix + rel
			abs = absPrefix + filepath.FromSlash(rel)
		}
		for len(w.dirs) > 0 && !strings.HasPrefix(name, w.dirs[len(w.dirs)-1].Entry.Path+"/") {
			w.dirs = w.dirs[:len(w.dirs)-1]
		}
		// Apply path exclusions before stat or opening an excluded directory.
		if matches(rule.excludes, rel) || w.protected.contains(abs, nil) {
			if w.note != nil {
				if err := waitBatch(); err != nil {
					return err
				}
				if e := w.note(name, "excluded"); e != nil {
					return e
				}
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if walkErr != nil {
			if rel == "." {
				return unavailableRoot{fmt.Errorf("read source %s at %s: %w", r.Name, logical, walkErr)}
			}

			if err := waitBatch(); err != nil {
				return err
			}
			if w.skipSourceIssue(name, sourceFilesystemError(walkErr)) {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			return walkErr
		}
		// This file coordinates running Codex processes and has no restore
		// value. Keep the exclusion specific so ordinary .lock files are backed up.
		if runtime.GOOS == "windows" && d.Type().IsRegular() &&
			strings.EqualFold(path.Base(rel), ".sqlite-maintenance.lock") && strings.EqualFold(filepath.Base(filepath.Dir(abs)), ".codex") {
			if w.note != nil {
				if err := waitBatch(); err != nil {
					return err
				}
				return w.note(name, codexMaintenanceLock)
			}
			return nil
		}
		selected := len(rule.includes) == 0 || matches(rule.includes, rel)
		if !selected && (!d.IsDir() || !rule.mayDescend(rel)) {
			if w.note != nil {
				if err := waitBatch(); err != nil {
					return err
				}
				if e := w.note(name, "outside include rules"); e != nil {
					return e
				}
			}
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// A path with undecodable bytes cannot be represented in a v1 manifest.
		// Check before stat so the omission carries the actual reason.
		if !utf8.ValidString(name) {

			if err := waitBatch(); err != nil {
				return err
			}
			if rel != "." && w.skipSourceIssue(name, errSourceEncoding) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			return fmt.Errorf("%q: %w", name, errSourceEncoding)
		}
		if w.countOnly != nil && !d.IsDir() {
			if d.Type().IsRegular() {
				return w.countOnly(false)
			}
			return nil
		}
		info, e := retrySourceLock(ctx, sourceInfo(root, rel, d))
		if e != nil {
			reason := sourceFilesystemError(e)
			if d.Type().IsRegular() {
				reason = fileReadIssue(reason)
			}

			if err := waitBatch(); err != nil {
				return err
			}
			if rel != "." && w.skipSourceIssue(name, reason) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			return e
		}
		if r.CheckSource != nil && !r.CheckSource(abs, info) {
			return fmt.Errorf("delegated source boundary changed")
		}
		// The same absolute path was checked before stat. Also catch
		// aliases and hard links once the file identity is available.
		if w.protected.sameFile(info) {
			if w.note != nil {
				if err := waitBatch(); err != nil {
					return err
				}
				if e = w.note(name, "protected local file"); e != nil {
					return e
				}
			}
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		reparse, e := retrySourceLock(ctx, func() (sourceReparse, error) { return sourceReparseType(real, rel, info) })
		if e != nil {

			if err := waitBatch(); err != nil {
				return err
			}
			if w.skipSourceIssue(name, sourceFilesystemError(&os.PathError{Op: "read reparse attributes", Path: abs, Err: e})) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			return fmt.Errorf("read reparse attributes for %s: %w", name, e)
		}
		if reparse == junctionSource {
			if w.note != nil {
				if err := waitBatch(); err != nil {
					return err
				}
				if err := w.note(name, windowsDirectoryJunction); err != nil {
					return err
				}
			}
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if reparse == offlineCloudSource {

			if err := waitBatch(); err != nil {
				return err
			}
			if w.skipSourceIssue(name, errOfflineSource) {
				return nil
			}
			return fmt.Errorf("%s: %w", name, errOfflineSource)
		}
		entry := sourceEntry(name, info)
		switch {
		case info.IsDir():
			entry.Kind = "dir"
		case info.Mode().IsRegular() || reparse == cloudSource:
			entry.Kind = "file"
			entry.Size = info.Size()
		case info.Mode()&fs.ModeSymlink != 0:
			entry.Kind = "symlink"
			entry.Target, e = retrySourceLock(ctx, func() (string, error) { return root.Readlink(rel) })
			if e != nil {

				if err := waitBatch(); err != nil {
					return err
				}
				if w.skipSourceIssue(name, sourceFilesystemError(e)) {
					return nil
				}
				return e
			}
			if runtime.GOOS == "windows" && !filepath.IsAbs(entry.Target) && filepath.VolumeName(entry.Target) == "" {
				entry.Target = filepath.ToSlash(entry.Target)
			}
		case info.Mode()&(fs.ModeSocket|fs.ModeNamedPipe|fs.ModeDevice) != 0:
			if w.note != nil {
				if err := waitBatch(); err != nil {
					return err
				}
				return w.note(name, systemSpecialEntry)
			}
			return nil
		default:

			if err := waitBatch(); err != nil {
				return err
			}
			if w.skipSourceIssue(name, ErrUnsupportedSourceType) {
				return nil
			}
			return fmt.Errorf("%s: %w; exclude it explicitly", name, ErrUnsupportedSourceType)
		}
		if !utf8.ValidString(entry.Target) {

			if err := waitBatch(); err != nil {
				return err
			}
			if rel != "." && w.skipSourceIssue(name, errSourceEncoding) {
				if info.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			return fmt.Errorf("%s: %w", name, errSourceEncoding)
		}
		item := sourceItem{Entry: entry, Info: info, Root: root, Rel: rel, Abs: abs, Cautious: r.Cautious || reparse == cloudSource, Frozen: r.OriginalPath != "", Cloud: reparse == cloudSource}
		if !selected && rel != "." {
			w.dirs = append(w.dirs, item)
			return nil
		}
		small := w.batch != nil && !item.Cautious && entry.Kind == "file" && entry.Size >= 0 && entry.Size <= minChunk && hardlinkCount(info) == 1
		if !small || len(w.dirs) > 0 {
			if err := flush(); err != nil {
				return err
			}
		}
		for _, parent := range w.dirs {
			if e := w.emit(parent); e != nil {
				return e
			}
		}
		w.dirs = nil
		if small {
			item.anchor = anchor
			if entry.Size > smallBatchBytes-batchBytes {
				if err := dispatch(); err != nil {
					return err
				}
			}
			batchBytes += entry.Size
			batch = append(batch, item)
			if len(batch) == smallBatchSize {
				return dispatch()
			}
			return nil
		}
		return handle(item, w.emit(item))
	})
	if e == nil {
		e = flush()
	} else if err := waitBatch(); err != nil {
		e = errors.Join(e, err)
	}
	if e != nil {
		return fmt.Errorf("scan %s: %w", r.Name, e)
	}
	if e = w.retryFiles(ctx, root, r, real, changed); e != nil {
		return fmt.Errorf("retry %s: %w", r.Name, e)
	}
	end, e := retrySourceLock(ctx, func() (os.FileInfo, error) { return os.Stat(r.Path) })
	if e != nil {
		return e
	}
	if !os.SameFile(start, end) {
		return fmt.Errorf("source root replaced during scan: %s", r.Name)
	}
	if marker != nil {
		m, e := root.Lstat(r.Marker)
		if e != nil {
			return e
		}
		if !os.SameFile(marker, m) {
			return fmt.Errorf("source marker replaced during scan: %s", r.Name)
		}
	}
	return nil
}

func (w *walker) skipSourceIssue(name string, err error) bool {
	if errors.Is(err, ErrSourceFileLocked) {
		if w.skipLocked != nil {
			w.skipLocked(name)
			return true
		}
	} else if w.skipUnavailable != nil && isSourceEntryIssue(err) {
		w.skipUnavailable(name, err)
		return true
	}
	return false
}

func (w *walker) skipSourceRoot(name string, err error) bool {
	var unavailable unavailableRoot
	if w.skipUnavailable == nil || !errors.As(err, &unavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrSourceFileLocked) {
		return w.skipSourceIssue(name, err)
	}
	w.skipUnavailable(name, err)
	return true
}

func Preview(ctx context.Context, opt model.Options, job model.Job, out io.Writer) error {
	if job.Database != nil {
		_, e := fmt.Fprintf(out, "include\t%s.sql (database %s)\n", job.Name, job.Database.Name)
		return e
	}
	p, e := protect(append(append([]string{}, opt.ExcludePaths...), opt.CacheDir))
	if e != nil {
		return e
	}
	w := walker{protected: p, emit: func(i sourceItem) error { _, e := fmt.Fprintf(out, "include\t%s\n", i.Entry.Path); return e }, note: func(n, r string) error { _, e := fmt.Fprintf(out, "exclude\t%s\t%s\n", n, r); return e }}
	var noteErr error
	w.skipUnavailable = func(name string, reason error) {
		if noteErr == nil {
			noteErr = w.note(name, reason.Error())
		}
	}
	if !opt.StrictLockedFiles {
		w.skipLocked = func(name string) { w.skipUnavailable(name, ErrSourceFileLocked) }
	}
	for _, r := range job.Roots {
		if e = w.walk(ctx, r); e != nil && !w.skipSourceRoot(r.Name, e) {
			return e
		}
	}
	return noteErr
}

// Estimate counts selected files and logical bytes using metadata only. The
// result is an estimate because sources can change between this walk and backup.
func Estimate(ctx context.Context, opt model.Options, job model.Job) (files, bytes int64, err error) {
	files, bytes, _, err = EstimateSelection(ctx, opt, job)
	return
}

// EstimateSelection also counts omitted source entries, separately from
// deliberate exclusions, so an unavailable root cannot appear empty.
func EstimateSelection(ctx context.Context, opt model.Options, job model.Job) (files, bytes, omitted int64, err error) {
	if job.Database != nil {
		return 0, 0, 0, nil
	}
	p, err := protect(append(append([]string{}, opt.ExcludePaths...), opt.CacheDir))
	if err != nil {
		return 0, 0, 0, err
	}
	type estimateResult struct {
		files, bytes, skipped, omitted int64
		notes                          []string
	}
	var skipped int64
	reported := 0
	nextReport := int64(50000)
	err = parallel.Each(ctx, opt.Workers, len(job.Roots), func(ctx context.Context, i int) (estimateResult, error) {
		var result estimateResult
		var pace inventoryPacer
		w := walker{protected: p, emit: func(item sourceItem) error {
			if item.Entry.Kind == "file" {
				result.files++
				result.bytes += item.Entry.Size
				if opt.BackgroundEstimate && result.files%512 == 0 {
					return pace.yield(ctx, opt.CacheDir)
				}
			}
			return nil
		}, note: func(name, reason string) error {
			result.skipped++
			if len(result.notes) < 10 {
				result.notes = append(result.notes, fmt.Sprintf("Skipped %q: %s", name, reason))
			}
			return nil
		}}
		w.skipUnavailable = func(name string, reason error) { result.omitted++; _ = w.note(name, reason.Error()) }
		if !opt.StrictLockedFiles {
			w.skipLocked = func(name string) { w.skipUnavailable(name, ErrSourceFileLocked) }
		}
		err := w.walk(ctx, job.Roots[i])
		if w.skipSourceRoot(job.Roots[i].Name, err) {
			err = nil
		}
		return result, err
	}, func(_ int, result estimateResult) error {
		files += result.files
		bytes += result.bytes
		if opt.Debug != nil {
			for _, note := range result.notes {
				if reported >= 10 {
					break
				}
				opt.Debug(note)
				reported++
			}
			if files >= nextReport {
				opt.Debug(fmt.Sprintf("Indexed %d files (%d logical bytes)", files, bytes))
				nextReport = (files/50000 + 1) * 50000
			}
		}
		skipped += result.skipped
		omitted += result.omitted
		return nil
	})
	if err != nil {
		return 0, 0, 0, err
	}
	if opt.Debug != nil && skipped > 10 {
		opt.Debug(fmt.Sprintf("Skipped %d source entries in total (first 10 shown)", skipped))
	}
	return files, bytes, omitted, nil
}

// Windows may enumerate a directory with a stale last-write timestamp until
// that directory is opened. Query the directory itself before recording it,
// without following a replacement link or changing the ordinary file path.
func sourceInfo(root *os.Root, rel string, d fs.DirEntry) func() (fs.FileInfo, error) {
	if runtime.GOOS != "windows" || rel == "." || !d.IsDir() {
		return d.Info
	}
	return func() (fs.FileInfo, error) {
		info, err := root.Lstat(rel)
		if err == nil && !info.IsDir() {
			return nil, errSourceChanged
		}
		return info, err
	}
}
