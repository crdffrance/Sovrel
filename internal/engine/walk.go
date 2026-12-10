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
	"strings"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
)

type rules struct{ includes, excludes []string }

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
		if name == n || strings.HasPrefix(name, n+string(filepath.Separator)) {
			return true
		}
	}
	if info != nil {
		for _, f := range p.files {
			if os.SameFile(f, info) {
				return true
			}
		}
	}
	return false
}

type sourceItem struct {
	Entry    model.Entry
	Info     os.FileInfo
	Root     *os.Root
	Rel      string
	Abs      string
	Cautious bool
	Frozen   bool
}
type walker struct {
	protected protectedPaths
	emit      func(sourceItem) error
	note      func(name, reason string) error
	dirs      []sourceItem
}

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
		real, e = filepath.EvalSymlinks(r.Path)
		logical = real
	} else {
		if !filepath.IsAbs(r.OriginalPath) {
			return fmt.Errorf("invalid original path for %s", r.Name)
		}
		logical = filepath.Clean(r.OriginalPath)
	}
	if e != nil {
		return fmt.Errorf("%s: %w", r.Name, e)
	}
	root, e := os.OpenRoot(real)
	if e != nil {
		return e
	}
	defer root.Close()
	start, e := root.Stat(".")
	if e != nil {
		return e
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
			return fmt.Errorf("source marker %s: %w", r.Marker, e)
		}
		if !marker.Mode().IsRegular() {
			return fmt.Errorf("marker must be a regular file: %s", r.Marker)
		}
	}
	w.dirs = nil
	e = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := path.Join(r.Name, rel)
		abs := filepath.Join(logical, filepath.FromSlash(rel))
		for len(w.dirs) > 0 && !strings.HasPrefix(name, w.dirs[len(w.dirs)-1].Entry.Path+"/") {
			w.dirs = w.dirs[:len(w.dirs)-1]
		}
		// Apply path exclusions before stat or opening an excluded directory.
		if matches(rule.excludes, rel) || w.protected.contains(abs, nil) {
			if w.note != nil {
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
			return walkErr
		}
		selected := len(rule.includes) == 0 || matches(rule.includes, rel)
		if !selected && (!d.IsDir() || !rule.mayDescend(rel)) {
			if w.note != nil {
				if e := w.note(name, "outside include rules"); e != nil {
					return e
				}
			}
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if w.protected.contains(abs, info) {
			if w.note != nil {
				if e = w.note(name, "protected local file"); e != nil {
					return e
				}
			}
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		uid, gid := sourceOwner(info)
		entry := model.Entry{Path: name, Mode: uint32(info.Mode()), Mtime: info.ModTime().UTC(), UID: uid, GID: gid}
		switch {
		case info.IsDir():
			entry.Kind = "dir"
		case info.Mode().IsRegular():
			entry.Kind = "file"
			entry.Size = info.Size()
		case info.Mode()&fs.ModeSymlink != 0:
			entry.Kind = "symlink"
			entry.Target, e = root.Readlink(rel)
			if e != nil {
				return e
			}
		default:
			return fmt.Errorf("%s is an unsupported special file; exclude it explicitly", name)
		}
		// JSON would otherwise silently replace invalid Linux filename bytes
		// with U+FFFD. Prefer an actionable error to a lossy restore.
		if !utf8.ValidString(entry.Path) || !utf8.ValidString(entry.Target) {
			return fmt.Errorf("unsupported non-UTF-8 pathname or link target: %q", entry.Path)
		}
		item := sourceItem{Entry: entry, Info: info, Root: root, Rel: rel, Abs: abs, Cautious: r.Cautious, Frozen: r.OriginalPath != ""}
		if !selected && rel != "." {
			w.dirs = append(w.dirs, item)
			return nil
		}
		for _, parent := range w.dirs {
			if e := w.emit(parent); e != nil {
				return e
			}
		}
		w.dirs = nil
		return w.emit(item)
	})
	if e != nil {
		return fmt.Errorf("scan %s: %w", r.Name, e)
	}
	end, e := os.Stat(r.Path)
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
	for _, r := range job.Roots {
		if e = w.walk(ctx, r); e != nil {
			return e
		}
	}
	return nil
}

// Estimate counts selected files and logical bytes using metadata only. The
// result is an estimate because sources can change between this walk and backup.
func Estimate(ctx context.Context, opt model.Options, job model.Job) (files, bytes int64, err error) {
	if job.Database != nil {
		return 0, 0, nil
	}
	p, err := protect(append(append([]string{}, opt.ExcludePaths...), opt.CacheDir))
	if err != nil {
		return 0, 0, err
	}
	type estimateResult struct {
		files, bytes, skipped int64
		notes                 []string
	}
	var skipped int64
	reported := 0
	nextReport := int64(50000)
	err = parallel.Each(ctx, opt.Workers, len(job.Roots), func(ctx context.Context, i int) (estimateResult, error) {
		var result estimateResult
		w := walker{protected: p, emit: func(item sourceItem) error {
			if item.Entry.Kind == "file" {
				result.files++
				result.bytes += item.Entry.Size
			}
			return nil
		}, note: func(name, reason string) error {
			result.skipped++
			if len(result.notes) < 10 {
				result.notes = append(result.notes, fmt.Sprintf("Skipped %q: %s", name, reason))
			}
			return nil
		}}
		err := w.walk(ctx, job.Roots[i])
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
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	if opt.Debug != nil && skipped > 10 {
		opt.Debug(fmt.Sprintf("Skipped %d source entries in total (first 10 shown)", skipped))
	}
	return files, bytes, nil
}
